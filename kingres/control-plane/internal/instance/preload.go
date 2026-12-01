// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package instance

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The extra preload libraries of the cluster (phase 15, "Preload allowlist"). The list is the same on every server of the cluster; it is kept in one file
// below the root of the manager, written atomically by the task preload.update, and appended to the fixed head by preloadListFor, so that every instance of
// the server renders the same shared_preload_libraries. The previous list is kept for the rollback.

const (
	extraPreloadFile = "preload-extra"
	// maxExtraPreload bounds the list.
	maxExtraPreload = 32
)

var libraryNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// ValidLibraryName says whether s can be a preload library name: lower-case letters, digits and underscore, as the registry has them.
func ValidLibraryName(s string) bool { return libraryNameRE.MatchString(s) }

func (m *Manager) extraPath() string { return filepath.Join(m.root, extraPreloadFile) }

// ExtraPreload returns the extra preload libraries of this server in their order; none when the file does not exist. A file with an invalid name is an
// error: the list is never rendered into a configuration file unchecked.
func (m *Manager) ExtraPreload() ([]string, error) {
	return readExtra(m.extraPath())
}

func readExtra(path string) ([]string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path below the manager root
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if !ValidLibraryName(l) {
			return nil, invalid("the extra preload list names %q, which is not a library name", trunc(l))
		}
		out = append(out, l)
	}
	if len(out) > maxExtraPreload {
		return nil, invalid("the extra preload list has more than %d libraries", maxExtraPreload)
	}
	return out, nil
}

// SetExtraPreload replaces the extra preload libraries. It is idempotent: when the file already holds the list nothing is written and the kept copy of the
// previous list is left alone (a step that runs again after a lost answer must not turn the previous list into the new one). It writes no instance file:
// EnsureConfig (and the reload that follows) brings the managed file of each instance up to date, and the new list takes effect at the next restart.
// The rollback of a task does not read the kept copy: it writes the previous list that the task recorded.
func (m *Manager) SetExtraPreload(libs []string) error {
	if len(libs) > maxExtraPreload {
		return invalid("more than %d libraries", maxExtraPreload)
	}
	seen := map[string]bool{}
	for _, l := range libs {
		if !ValidLibraryName(l) || seen[l] {
			return invalid("library %q is not valid or is listed twice", trunc(l))
		}
		seen[l] = true
	}
	want := ""
	if len(libs) > 0 {
		want = strings.Join(libs, "\n") + "\n"
	}
	old, err := os.ReadFile(m.extraPath()) //nolint:gosec // path below the manager root
	switch {
	case err == nil && string(old) == want:
		return nil
	case err == nil:
		if err := writeAtomic(m.extraPath()+".prev", old); err != nil {
			return err
		}
	case errors.Is(err, fs.ErrNotExist):
		if want == "" {
			return nil
		}
		if err := writeAtomic(m.extraPath()+".prev", nil); err != nil {
			return err
		}
	default:
		return err
	}
	return writeAtomic(m.extraPath(), []byte(want))
}

// withExtras appends the extra libraries to a list of the fixed head. A library that the head has already is not added twice.
func withExtras(head string, extras []string) string {
	if len(extras) == 0 {
		return head
	}
	parts := strings.Split(head, ",")
	have := map[string]bool{}
	for _, p := range parts {
		have[strings.TrimSpace(p)] = true
	}
	for _, e := range extras {
		if !have[e] {
			parts = append(parts, e)
		}
	}
	return strings.Join(parts, ",")
}

// PreloadList returns the shared_preload_libraries that a new managed file of the instance gets (the fixed head, then the extra libraries).
func (m *Manager) PreloadList(id int) string { return m.preloadListFor(id) }

// FixedPreload returns the fixed head of the preload list that this installation can use: PreloadLibraries, without kingres_columnar when the library
// file is missing (see preloadList).
func (m *Manager) FixedPreload() []string { return strings.Split(m.preloadList(), ",") }

// LibraryFile describes a library of the installation.
type LibraryFile struct {
	Name    string
	Path    string
	Exists  bool
	SHA256  string
	PkgLibD string
}

// Library looks the library file up in the package library directory of the installation (pg_config --pkglibdir) and, when it is there, computes its
// SHA-256. When pg_config cannot be run, the library is reported as not existing: a list that names a file that cannot be found must not be written.
func (m *Manager) Library(ctx context.Context, name string) (LibraryFile, error) {
	lf := LibraryFile{Name: name}
	if !ValidLibraryName(name) {
		return lf, invalid("library %q", trunc(name))
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	dir, err := m.run(cctx, "pg_config", "--pkglibdir")
	if err != nil || dir == "" {
		return lf, nil
	}
	lf.PkgLibD = dir
	for _, ext := range []string{".so", ".dylib", ".dll"} {
		p := filepath.Join(dir, name+ext)
		f, err := os.Open(p) //nolint:gosec // a name that ValidLibraryName accepted, below the library directory of pg_config
		if err != nil {
			continue
		}
		h := sha256.New()
		_, cerr := io.Copy(h, f)
		_ = f.Close()
		if cerr != nil {
			return lf, cerr
		}
		lf.Path, lf.Exists, lf.SHA256 = p, true, hex.EncodeToString(h.Sum(nil))
		return lf, nil
	}
	return lf, nil
}

// ScratchResult is the outcome of ScratchStart.
type ScratchResult struct {
	// OK is true when the scratch instance accepted a connection with the list.
	OK bool
	// Log holds the first lines of the log (or of the output of pg_ctl) when it did not.
	Log string
}

// ScratchStart starts a throwaway instance with shared_preload_libraries set to libs and reports whether it comes up. It is the only test that is faithful
// to a restart: the same _PG_init, shared memory requests and worker registration run in the postmaster of the scratch instance, before the live instance
// is touched. The instance is made below the root of the manager, listens on a free port of the loopback address only and has no unix socket, with max_worker_processes as given
// (0 keeps the default), and is removed at the end whatever happens.
func (m *Manager) ScratchStart(ctx context.Context, libs []string, maxWorkers int) (ScratchResult, error) {
	for _, l := range libs {
		if !ValidLibraryName(l) {
			return ScratchResult{}, invalid("library %q", trunc(l))
		}
	}
	m.sweepScratch(ctx)
	dir, err := os.MkdirTemp(m.root, "scratch-preload-")
	if err != nil {
		return ScratchResult{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	data := filepath.Join(dir, "data")
	ictx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if out, err := m.run(ictx, "initdb", "-D", data, "-U", ServiceRole, "-E", "UTF8", "--auth=reject", "--no-sync", "--no-instructions"); err != nil {
		return ScratchResult{}, fmt.Errorf("instance: initdb of the scratch instance: %w: %s", err, firstLines(out, 5))
	}
	port, err := freeLocalPort()
	if err != nil {
		return ScratchResult{}, err
	}
	conf := []string{
		"port = " + fmt.Sprint(port),
		"listen_addresses = '127.0.0.1'", // no unix socket: its path would have to be short, and the data directory is below a long root
		"unix_socket_directories = ''",
		"shared_preload_libraries = '" + strings.Join(libs, ",") + "'",
		"shared_buffers = 16MB", "max_connections = 10", "fsync = off", "autovacuum = off",
		"wal_level = logical", "max_wal_senders = 4", "max_replication_slots = 4",
	}
	if maxWorkers > 0 {
		conf = append(conf, fmt.Sprintf("max_worker_processes = %d", maxWorkers))
	}
	f, err := os.OpenFile(filepath.Join(data, "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0) //nolint:gosec // below the scratch directory
	if err != nil {
		return ScratchResult{}, err
	}
	_, werr := f.WriteString("\n" + strings.Join(conf, "\n") + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return ScratchResult{}, werr
	}
	logFile := filepath.Join(dir, "log")
	out, startErr := m.run(ictx, "pg_ctl", "start", "-D", data, "-w", "-t", secs(m.startTO), "-l", logFile)
	if startErr == nil {
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), m.stopTO)
		defer scancel()
		_, _ = m.run(sctx, "pg_ctl", "stop", "-D", data, "-m", "immediate", "-w", "-t", secs(m.stopTO))
		return ScratchResult{OK: true}, nil
	}
	// pg_ctl may have left a postmaster behind that did not finish its start.
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), m.stopTO)
	defer scancel()
	_, _ = m.run(sctx, "pg_ctl", "stop", "-D", data, "-m", "immediate", "-w", "-t", secs(m.stopTO))
	log := readFirstLines(logFile, 8)
	if log == "" {
		log = firstLines(out, 8)
	}
	return ScratchResult{OK: false, Log: log}, nil
}

func freeLocalPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// secretLineRE matches a line that may hold a secret: it is never passed on.
var secretLineRE = regexp.MustCompile(`(?i)password|passwd|secret|pwfile|token|scram|md5`)

// firstLines returns the first n lines of s, without a line that holds a password-like word, joined by " | ".
func firstLines(s string, n int) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" && !secretLineRE.MatchString(l) {
			out = append(out, l)
		}
		if len(out) == n {
			break
		}
	}
	j := strings.Join(out, " | ")
	if len(j) > 600 {
		j = j[:600] + "..."
	}
	return j
}

func readFirstLines(path string, n int) string {
	f, err := os.Open(path) //nolint:gosec // below the scratch directory
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	var lines []string
	for sc.Scan() && len(lines) < n {
		lines = append(lines, sc.Text())
	}
	return firstLines(strings.Join(lines, "\n"), n)
}

// scratchMaxAge is how old a scratch directory must be before it is taken for an orphan: a scratch start takes seconds, so a directory of several minutes was
// left by a kingresd that was killed in the middle of one.
const scratchMaxAge = 10 * time.Minute

// sweepScratch removes the scratch directories that an earlier kingresd left behind: a postmaster that is still running from one of them is stopped through
// its pid file first (pg_ctl refuses a directory that is not a postmaster's).
func (m *Manager) sweepScratch(ctx context.Context) {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "scratch-preload-") {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < scratchMaxAge {
			continue
		}
		dir := filepath.Join(m.root, e.Name())
		data := filepath.Join(dir, "data")
		if _, err := os.Stat(filepath.Join(data, "postmaster.pid")); err == nil {
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.stopTO)
			_, _ = m.run(sctx, "pg_ctl", "stop", "-D", data, "-m", "immediate", "-w", "-t", secs(m.stopTO))
			cancel()
		}
		if err := os.RemoveAll(dir); err != nil {
			m.log.Warn("removing an orphaned scratch directory failed", "dir", dir, "error", err)
		}
	}
}

// ExtensionFile reads a file of the extensions directory of the installation (<prefix>/extensions, next to the binary directory) and gives its SHA-256. rel is
// a relative path of letters, digits, dot, underscore, plus and hyphen with slashes; exists is false for a file that is not there.
func (m *Manager) ExtensionFile(rel string) (sha string, exists bool, err error) {
	if rel == "" || strings.Contains(rel, "..") || strings.HasPrefix(rel, "/") || !extFileRE.MatchString(rel) {
		return "", false, invalid("extension file %q", trunc(rel))
	}
	f, err := os.Open(filepath.Join(filepath.Dir(m.bin), "extensions", filepath.FromSlash(rel))) //nolint:gosec // rel is checked above
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false, err
	}
	return hex.EncodeToString(h.Sum(nil)), true, nil
}

var extFileRE = regexp.MustCompile(`^[A-Za-z0-9._+/-]+$`)

// ManagedPreload reads the shared_preload_libraries line of the managed configuration of instance id. present is false when the instance has no managed
// configuration (yet): a standby whose copy is still being made has a directory and no pgdata, and nothing in it can be read or written.
func (m *Manager) ManagedPreload(id int) (libs []string, present bool, err error) {
	data, err := m.DataDir(id)
	if err != nil {
		return nil, false, err
	}
	b, err := os.ReadFile(filepath.Join(data, "kingres-managed.conf")) //nolint:gosec // path below the manager root
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	for _, l := range strings.Split(preloadOf(string(b)), ",") {
		if l = strings.TrimSpace(l); l != "" {
			libs = append(libs, l)
		}
	}
	return libs, true, nil
}

// HasDataDir says whether the data directory of instance id exists: a standby that is being copied has not got one until the base backup has begun.
func (m *Manager) HasDataDir(id int) bool {
	data, err := m.DataDir(id)
	if err != nil {
		return false
	}
	st, err := os.Stat(data)
	return err == nil && st.IsDir()
}

// CopyInProgress says that the instance is a copy that is not complete: the mark of an unfinished copy is there (InitStandby writes it first and clears it last, so
// it covers the whole copy), or there is no data directory yet. Nothing is written into such an instance by the preload task; the copy reads the list itself when it
// is done. A data directory without its managed configuration and without the mark is NOT a copy: it is damaged, and the write fails at once, as it always did.
func (m *Manager) CopyInProgress(id int) bool {
	return m.CopyUnfinished(id) || !m.HasDataDir(id)
}

// EnsureAllConfigs brings the managed configuration of every instance of this server up to date with the preload list. An instance that is a copy in progress
// (CopyInProgress: a standby that is being made has the mark of an unfinished copy, or no data directory yet) is left out: it is not there yet, and it reads the list
// itself when its copy is done. The read back of the preload task finds it and waits for it. A directory that is damaged (a data directory without its managed configuration and without the mark) is an error at once.
func (m *Manager) EnsureAllConfigs() error {
	for _, id := range m.IDs() {
		if m.CopyInProgress(id) {
			continue
		}
		if _, err := m.EnsureConfig(id); err != nil {
			return fmt.Errorf("instance %d: %w", id, err)
		}
	}
	return nil
}
