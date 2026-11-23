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

// SetExtraPreload replaces the extra preload libraries and keeps the previous list for RestoreExtraPreload. It writes no instance file: EnsureConfig
// (and the reload that follows) brings the managed file of each instance up to date, and the new list takes effect at the next restart.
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
	if old, err := os.ReadFile(m.extraPath()); err == nil { //nolint:gosec // path below the manager root
		if err := writeAtomic(m.extraPath()+".prev", old); err != nil {
			return err
		}
	} else if errors.Is(err, fs.ErrNotExist) {
		if err := writeAtomic(m.extraPath()+".prev", nil); err != nil {
			return err
		}
	} else {
		return err
	}
	return writeAtomic(m.extraPath(), []byte(strings.Join(libs, "\n")+"\n"))
}

// RestoreExtraPreload puts back the list that SetExtraPreload replaced (the empty list when there was none).
func (m *Manager) RestoreExtraPreload() error {
	b, err := os.ReadFile(m.extraPath() + ".prev") //nolint:gosec // path below the manager root
	if errors.Is(err, fs.ErrNotExist) {
		return nil // nothing was replaced
	}
	if err != nil {
		return err
	}
	return writeAtomic(m.extraPath(), b)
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
	dir, err := os.MkdirTemp(m.root, "scratch-preload-")
	if err != nil {
		return ScratchResult{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	data := filepath.Join(dir, "data")
	ictx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if out, err := m.run(ictx, "initdb", "-D", data, "-U", ServiceRole, "-E", "UTF8", "--auth=trust", "--no-sync", "--no-instructions"); err != nil {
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

// firstLines returns the first n lines of s, without a line that holds a password-like word, joined by " | ".
func firstLines(s string, n int) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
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
