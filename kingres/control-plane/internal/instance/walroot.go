// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// The WAL directory of an instance (phase 20, design section 17). The WAL of the instances of a server lives below one fixed root; the layout below it is
//
//	<root>/.kingres-wal-root        the root marker (cluster id, server id)
//	<root>/<instance>/              one per instance, mode 0700
//	<root>/<instance>/.kingres-wal  the instance marker (cluster id, instance id, a random token)
//	<root>/<instance>/pg_wal/       the WAL itself: the target of the link <data directory>/pg_wal
//
// The markers are beside pg_wal, never in it, so pg_rewind and pg_basebackup never see them. An instance that has no WalRoot in its settings is not
// touched by any of this (it behaves as in 0.2.0).

// ErrWalDirectoryUnrecognised means the WAL directory of an instance, or the root it lives in, is not what the settings say (a device that is not
// mounted, a marker that names another cluster or instance, a file system that is not on the allowlist). The instance is not started and nothing is
// created on a mount point that is empty.
var ErrWalDirectoryUnrecognised = errors.New("instance: the WAL directory is not recognised")

// WalError is a refusal of the WAL layout with its reason.
type WalError struct{ Reason string }

func (e *WalError) Error() string {
	return "instance: the WAL directory is not recognised: " + e.Reason
}

// Is makes errors.Is(err, ErrWalDirectoryUnrecognised) true.
func (e *WalError) Is(target error) bool { return target == ErrWalDirectoryUnrecognised }

func walErr(format string, a ...any) error { return &WalError{Reason: fmt.Sprintf(format, a...)} }

// WalRootDir is the WAL root of this manager (walcheck.Root unless the options say otherwise, which only tests do).
func (m *Manager) WalRootDir() string {
	if m.walRoot != "" {
		return m.walRoot
	}
	return walcheck.Root
}

// walDirOf is <root>/<instance>.
func (m *Manager) walDirOf(id int) string { return filepath.Join(m.WalRootDir(), strconv.Itoa(id)) }

// SetWalFsType replaces the reading of the file system type (tests).
func (m *Manager) SetWalFsType(f func(path string) (string, error)) { m.walFsType = f }

func (m *Manager) fsTypeOf(p string) (string, error) {
	if m.walFsType != nil {
		return m.walFsType(p)
	}
	return walcheck.FsTypeOf(p)
}

// WalMoveExpect tells the manager which token an instance under a move must carry for the link target it has (the guard of the move). ok is false when
// the instance has no move and the token of the local settings is expected.
type WalMoveExpect func(id int, linkTarget string) (token string, ok bool)

// SetWalMoveHook installs the reader of the expected token of an instance under a move.
func (m *Manager) SetWalMoveHook(f WalMoveExpect) { m.walMoveToken = f }

// walRefused records the instances whose start the WAL check refused (the alert walDirectoryUnrecognised reads it).
type walRefused struct {
	mu sync.Mutex
	by map[int]string
}

func (r *walRefused) set(id int, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.by == nil {
		r.by = map[int]string{}
	}
	r.by[id] = reason
}

func (r *walRefused) clear(id int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.by, id)
}

// WalRefused returns the instances whose last start was refused because the WAL directory is not recognised, with the reason.
func (m *Manager) WalRefused() map[int]string {
	m.walRef.mu.Lock()
	defer m.walRef.mu.Unlock()
	out := make(map[int]string, len(m.walRef.by))
	for k, v := range m.walRef.by {
		out[k] = v
	}
	return out
}

// WantsWal says that the settings place the WAL of the instance below the root.
func (s ManagedSettings) WantsWal() bool { return s.WalRoot != "" }

// WithWal returns s with the placement of the WAL of the instance (a small writer of its own fields only; the token is made by the manager).
func (s ManagedSettings) WithWal(root, cluster, server, device string) ManagedSettings {
	s.WalRoot, s.WalCluster, s.WalServer, s.WalDevice = root, cluster, server, device
	return s
}

func newWalToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// checkRootMarker reads the root marker and checks it names this cluster and server.
func (m *Manager) checkRootMarker(cluster, server string) error {
	b, err := os.ReadFile(filepath.Join(m.WalRootDir(), walcheck.RootMarker)) //nolint:gosec // fixed name below the WAL root
	if err != nil {
		return walErr("the root marker of %s is missing (the device may not be mounted)", m.WalRootDir())
	}
	if string(b) != walcheck.MarkerText(cluster, server) {
		return walErr("the root marker of %s names another cluster or server", m.WalRootDir())
	}
	return nil
}

// instanceMarkerAt reads the marker of the instance directory dir and returns its cluster and token; the instance in it must be id.
func instanceMarkerAt(dir string, id int) (cluster, token string, err error) {
	b, err := os.ReadFile(filepath.Join(dir, walcheck.InstanceMarker)) //nolint:gosec // fixed name below the WAL root
	if err != nil {
		return "", "", err
	}
	f := strings.Fields(strings.TrimSpace(string(b)))
	if len(f) != 4 || f[0] != "kingres-wal" {
		return "", "", errors.New("malformed marker")
	}
	for _, p := range f[1:] {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			return "", "", errors.New("malformed marker")
		}
		switch k {
		case "cluster":
			cluster = v
		case "instance":
			if v != strconv.Itoa(id) {
				return "", "", fmt.Errorf("the marker names instance %s", v)
			}
		case "token":
			token = v
		}
	}
	return cluster, token, nil
}

func dirEmpty(p string) bool {
	ents, err := os.ReadDir(p)
	return err == nil && len(ents) == 0
}

// prepareWal creates the instance directory below the root with its marker and a new token, and returns the directory pg_wal will be made in (absent, or an
// empty directory left by an earlier try of this instance). It records the token in s. A leftover directory of another instance or cluster is refused and
// never deleted.
func (m *Manager) prepareWal(id int, s *ManagedSettings) (waldir string, err error) {
	if s.WalRoot != m.WalRootDir() {
		return "", invalid("the WAL root %q is not the root of this server", trunc(s.WalRoot))
	}
	if s.WalCluster == "" || s.WalServer == "" {
		return "", invalid("the WAL root needs the cluster and the server")
	}
	if err := m.checkRootMarker(s.WalCluster, s.WalServer); err != nil {
		return "", err
	}
	if fs, ferr := m.fsTypeOf(m.WalRootDir()); ferr == nil && !walcheck.SupportedFilesystems[fs] {
		return "", walErr("the file system type %q is not supported for the WAL", fs)
	}
	token, err := newWalToken()
	if err != nil {
		return "", err
	}
	dir := m.walDirOf(id)
	waldir = filepath.Join(dir, "pg_wal")
	if st, serr := os.Lstat(dir); serr == nil {
		if !st.IsDir() {
			return "", walErr("%s is not a directory", dir)
		}
		cl, _, merr := instanceMarkerAt(dir, id)
		if merr != nil || cl != s.WalCluster {
			return "", walErr("%s is the directory of another instance or cluster; it is never reused or deleted", dir)
		}
		if _, werr := os.Lstat(waldir); werr == nil && !dirEmpty(waldir) {
			return "", walErr("%s is not empty", waldir)
		}
	} else if errors.Is(serr, os.ErrNotExist) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return "", fmt.Errorf("instance: creating %s: %w", dir, err)
		}
	} else {
		return "", serr
	}
	if err := writeAtomic(filepath.Join(dir, walcheck.InstanceMarker), []byte(walcheck.InstanceMarkerText(s.WalCluster, id, token))); err != nil {
		return "", err
	}
	s.WalToken = token
	return waldir, nil
}

// removeWalDirectory removes the instance directory below the root after its marker matched the token; a directory that is not ours is left (and the
// reason is returned). The root itself is never removed.
func (m *Manager) removeWalDirectory(id int, s ManagedSettings) error {
	dir := m.walDirOf(id)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	cl, token, err := instanceMarkerAt(dir, id)
	if err != nil || cl != s.WalCluster || token != s.WalToken || s.WalToken == "" {
		return walErr("the marker of %s is not this instance's; the directory is left", dir)
	}
	return os.RemoveAll(dir)
}

// removeWalOfInstance is what Remove does for an instance with a WAL root: remove its directory below the root when the link of pg_wal points into it
// and the marker matches, and the root marker when no other instance directory is left, so that a new setup on the same device is accepted. A leftover
// is reported, not deleted.
func (m *Manager) removeWalOfInstance(id int, s ManagedSettings) error {
	data, _ := m.DataDir(id)
	want := filepath.Join(m.walDirOf(id), "pg_wal")
	if tgt, err := os.Readlink(filepath.Join(data, "pg_wal")); err == nil && filepath.Clean(tgt) != filepath.Clean(want) {
		return walErr("pg_wal of instance %d is a link to %s, not into the WAL root", id, tgt)
	}
	if err := m.removeWalDirectory(id, s); err != nil {
		return err
	}
	ents, err := os.ReadDir(m.WalRootDir())
	if err != nil {
		return nil
	}
	for _, e := range ents {
		if n := e.Name(); n != "lost+found" && n != walcheck.RootMarker {
			return nil // another instance of this server still lives here
		}
	}
	rm := filepath.Join(m.WalRootDir(), walcheck.RootMarker)
	if b, err := os.ReadFile(rm); err == nil && string(b) == walcheck.MarkerText(s.WalCluster, s.WalServer) { //nolint:gosec // fixed name below the WAL root
		_ = os.Remove(rm)
	}
	return nil
}

// emptyWalOf empties pg_wal below the root of an instance (the directory only, after the marker matched) and keeps the marker: a rebuild of a standby
// needs the directory absent or empty for pg_basebackup --waldir.
func (m *Manager) emptyWalOf(id int, s ManagedSettings) (waldir string, err error) {
	cl, token, err := instanceMarkerAt(m.walDirOf(id), id)
	if err != nil || cl != s.WalCluster || token != s.WalToken || s.WalToken == "" {
		return "", walErr("the marker of %s is not this instance's", m.walDirOf(id))
	}
	waldir = filepath.Join(m.walDirOf(id), "pg_wal")
	if err := os.RemoveAll(waldir); err != nil {
		return "", fmt.Errorf("instance: emptying %s: %w", waldir, err)
	}
	return waldir, nil
}

// checkWalAtStart is the check of every start: the link of pg_wal exists, is a directory named pg_wal inside an instance directory whose marker holds
// this cluster, this instance and the expected token, and the file system type is on the allowlist. An instance without a WalRoot, and without a move
// under way, is not looked at (rule 1: an instance of 0.2.0 with a link of an operator's making starts as before). The device number is not a condition.
func (m *Manager) checkWalAtStart(id int) error {
	s, err := m.Settings(id)
	if err != nil {
		s = ManagedSettings{}
	}
	data, _ := m.DataDir(id)
	link := filepath.Join(data, "pg_wal")
	tgt, lerr := os.Readlink(link)
	token, moving := "", false
	if m.walMoveToken != nil && lerr == nil {
		token, moving = m.walMoveToken(id, tgt)
	}
	if !moving {
		if !s.WantsWal() {
			return nil
		}
		token = s.WalToken
	}
	fail := func(reason string) error {
		m.walRef.set(id, reason)
		return walErr("%s", reason)
	}
	if lerr != nil {
		return fail("pg_wal of the instance is not a link into the WAL root")
	}
	if !filepath.IsAbs(tgt) {
		tgt = filepath.Join(data, tgt)
	}
	st, err := os.Stat(tgt)
	if err != nil || !st.IsDir() {
		return fail("the WAL directory " + tgt + " does not exist (the device may not be mounted)")
	}
	instDir := filepath.Dir(tgt)
	if filepath.Base(tgt) != "pg_wal" {
		return fail("the link of pg_wal does not point at a directory named pg_wal")
	}
	cl, tok, err := instanceMarkerAt(instDir, id)
	if err != nil {
		return fail("the marker of the WAL directory is missing or is not this instance's")
	}
	if s.WalCluster != "" && cl != s.WalCluster {
		return fail("the marker of the WAL directory names another cluster")
	}
	if tok != token || token == "" {
		return fail("the marker of the WAL directory carries another token")
	}
	if fs, ferr := m.fsTypeOf(tgt); ferr == nil && !walcheck.SupportedFilesystems[fs] {
		return fail("the file system type " + fs + " is not supported for the WAL")
	}
	m.walRef.clear(id)
	return nil
}

// removeMovedWalDirs removes the directories pg_wal.kingres-moved-* that a base backup of an instance under a move brought into the data directory of a
// new standby: the old WAL of a move belongs to the instance that was moved, never to a copy of it.
func removeMovedWalDirs(data string) error {
	ents, err := os.ReadDir(data)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "pg_wal.kingres-moved-") {
			if err := os.RemoveAll(filepath.Join(data, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// WalMarkerState says whether the marker beside the WAL directory of the instance is its own: ok, missing or mismatch.
func (m *Manager) WalMarkerState(id int, s ManagedSettings) string {
	cl, token, err := instanceMarkerAt(m.walDirOf(id), id)
	switch {
	case err != nil && errors.Is(err, os.ErrNotExist):
		return "missing"
	case err != nil, cl != s.WalCluster, token != s.WalToken:
		return "mismatch"
	}
	return "ok"
}
