// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ErrNotHalfMade means that the directory of a standby id is not proved to be the leftover of a creation that was cut off, so it is neither removed nor reused
// (fail closed): the caller reports it and an operator decides.
var ErrNotHalfMade = errors.New("instance: the directory is not proved to be a half-made standby")

// RemoveHalfMadeStandby removes the directory of standby id (from is the instance whose WAL settings name the cluster and server of this one, the own instance of the server) when it is proved to be what a creation of the standby (InitStandby) left behind when the process
// ended in the middle of it, before the instance had a valid marker. Exists does not see such a directory, so nothing else removes it and InitStandby refuses
// it with ErrExists on every try. It returns false and no error when there is no directory. It never touches a directory that has a valid marker (an
// instance of ours: its removal is Remove, under the proof of the caller), and it refuses (ErrNotHalfMade) unless all of this holds:
//   - the id is a standby id, and the directory is a real directory, not a link;
//   - the marker is absent, or is a regular file that is not a marker at all (a cut-off write): one that parses as a marker, of any node, is a real one;
//   - there is no postmaster.pid in the data directory, which is not a link (a stale file is refused as well: it says an instance lived there);
//   - the role file is absent, or valid and says standby;
//   - with no data directory the directory holds only names that InitStandby writes (unknownEntry), so that nothing else is deleted with it;
//   - and the data is a copy of ours that no registration can need: there is no data directory yet, or the mark of an unfinished copy is there (written
//     before the first byte of the copy), or the role file says standby and standby.signal is there (a standby whose removal was cut off).
//
// A leftover WAL directory of the standby below the WAL root is removed after it, under its own proofs (removeLeftoverStandbyWal); when those fail the error names the path.
//
// The caller holds the lock of the lifecycle and has checked that the standby has no complete record of its own.
func (m *Manager) RemoveHalfMadeStandby(id, from int) (bool, error) {
	dir, err := m.Dir(id)
	if err != nil {
		return false, err
	}
	if !IsStandbyDirID(id) {
		return false, fmt.Errorf("%w: %d is not a standby id", ErrNotHalfMade, id)
	}
	st, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, m.removeLeftoverStandbyWal(id, from) // the end of the process after the WAL directory was made and before the instance directory
	}
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrNotHalfMade, err)
	}
	if !st.IsDir() {
		return false, fmt.Errorf("%w: %s is not a directory", ErrNotHalfMade, dir)
	}
	if _, err := m.Managed(id); err == nil {
		return false, fmt.Errorf("%w: %s has a valid marker", ErrNotHalfMade, dir)
	}
	mp := filepath.Join(dir, MarkerName)
	if mst, err := os.Lstat(mp); err == nil {
		if !mst.Mode().IsRegular() {
			return false, fmt.Errorf("%w: the marker of %s is not a regular file", ErrNotHalfMade, dir)
		}
		b, rerr := os.ReadFile(mp) //nolint:gosec // path below the manager root
		if rerr != nil {
			return false, fmt.Errorf("%w: %w", ErrNotHalfMade, rerr)
		}
		var mk Marker
		if json.Unmarshal(b, &mk) == nil {
			return false, fmt.Errorf("%w: the marker of %s is complete", ErrNotHalfMade, dir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("%w: %w", ErrNotHalfMade, err)
	}
	data := filepath.Join(dir, "pgdata")
	dst, derr := os.Lstat(data)
	hasData := derr == nil
	if derr != nil && !errors.Is(derr, os.ErrNotExist) {
		return false, fmt.Errorf("%w: %w", ErrNotHalfMade, derr)
	}
	if hasData {
		if !dst.IsDir() {
			return false, fmt.Errorf("%w: the data directory of %s is not a directory", ErrNotHalfMade, dir)
		}
		if _, err := os.Lstat(filepath.Join(data, "postmaster.pid")); !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("%w: %s has or may have had a running instance", ErrNotHalfMade, dir)
		}
		if tgt, err := os.Readlink(filepath.Join(data, "pg_wal")); err == nil && m.linkTarget(filepath.Join(data, "pg_wal"), tgt) != m.absPath(filepath.Join(m.walDirOf(id), "pg_wal")) {
			return false, fmt.Errorf("%w: pg_wal of %s is a link to %s, not to the WAL directory of this standby", ErrNotHalfMade, dir, tgt)
		}
	}
	r, roleExists, err := m.RoleOf(id)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrNotHalfMade, err)
	}
	if roleExists && !r.IsStandby() {
		return false, fmt.Errorf("%w: the role file of %s does not say standby", ErrNotHalfMade, dir)
	}
	if hasData && !m.CopyUnfinished(id) {
		sig, serr := os.Lstat(filepath.Join(data, "standby.signal"))
		if !roleExists || serr != nil || !sig.Mode().IsRegular() {
			return false, fmt.Errorf("%w: %s holds data that is not marked as an unfinished copy and is not proved to be a standby", ErrNotHalfMade, dir)
		}
	}
	if !hasData {
		if name, err := m.unknownEntry(dir); err != nil {
			return false, fmt.Errorf("%w: reading %s: %w", ErrNotHalfMade, dir, err)
		} else if name != "" {
			return false, fmt.Errorf("%w: %s holds the entry %s, which a creation of a standby does not write", ErrNotHalfMade, dir, filepath.Join(dir, name))
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return false, fmt.Errorf("instance: removing %s: %w", dir, err)
	}
	if sock, err := m.SocketDir(id); err == nil && m.sockBase != "" {
		_ = os.RemoveAll(sock)
	}
	return true, m.removeLeftoverStandbyWal(id, from)
}

// creationEntries are the names InitStandby writes into the directory of a standby before the data directory exists: the marker (and the temporary file of its
// atomic write), the role file, the trust file, the mark of an unfinished copy, the mark of an instance that never ran, the temporary files of pki.WriteFile, and
// the socket directory when it lies in the instance directory ("run"). Anything else in a directory without data is not ours to delete.
func creationEntries(name string) bool {
	switch name {
	case MarkerName, MarkerName + ".tmp", RoleFileName, TrustFile, TrustFile + ".tmp", CopyUnfinishedMarker, NeverStartedMarker, NeverStartedMarker + ".tmp", OperatorStoppedMarker, OperatorStoppedMarker + ".tmp", "run":
		return true
	}
	return strings.HasPrefix(name, ".pki-")
}

// unknownEntry returns the first entry of dir that creationEntries does not know ("" when there is none).
func (m *Manager) unknownEntry(dir string) (string, error) {
	ents, err := m.readDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range ents {
		if !creationEntries(e.Name()) {
			return e.Name(), nil
		}
	}
	return "", nil
}

func (m *Manager) lstat(p string) (os.FileInfo, error) {
	if m.fsLstat != nil {
		return m.fsLstat(p)
	}
	return os.Lstat(p)
}

func (m *Manager) readlink(p string) (string, error) {
	if m.fsReadlink != nil {
		return m.fsReadlink(p)
	}
	return os.Readlink(p)
}

func (m *Manager) readDir(p string) ([]os.DirEntry, error) {
	if m.fsReadDir != nil {
		return m.fsReadDir(p)
	}
	return os.ReadDir(p)
}

// absPath is the cleaned absolute path of p (p itself when it cannot be made absolute).
func (m *Manager) absPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return filepath.Clean(p)
}

// linkTarget is the cleaned absolute target of the link at path whose Readlink result is tgt: a relative target is read against the directory of the link.
func (m *Manager) linkTarget(path, tgt string) string {
	if !filepath.IsAbs(tgt) {
		tgt = filepath.Join(filepath.Dir(path), tgt)
	}
	return m.absPath(tgt)
}

// removeLeftoverStandbyWal removes the directory of the WAL of standby id below the WAL root (<root>/<id>) that a creation which was cut off left behind
// (the end of the process after prepareWal, or a SIGKILL of pg_basebackup that wrote into it): prepareWal refuses a pg_wal that is not empty, so without it
// every try fails again. It is called with the instance directory of id gone (removed by RemoveHalfMadeStandby, or never made), and it removes the directory
// only when all of this holds, and otherwise refuses with ErrNotHalfMade naming the path (the directory is left):
//   - there is none: nothing to do;
//   - it is a real directory, not a link, directly below the configured root (not a path that leaves it), and so is its pg_wal when it exists;
//   - the root of this server is proved the way the start of an instance proves it (checkRootMarker): the settings of instance from place its WAL below this
//     root, and the root marker names exactly the WalCluster and WalServer of those settings; the instance marker of the directory names this instance id and
//     that cluster; a directory with no instance marker is removed only when it is empty;
//   - no instance directory of id is left (any error but "does not exist" refuses), the instance directories can be listed, and no other instance has a
//     pg_wal that is a link into it (a relative target is read against its link; paths are compared cleaned and absolute).
func (m *Manager) removeLeftoverStandbyWal(id, from int) error {
	root := m.absPath(m.WalRootDir())
	wdir := m.absPath(m.walDirOf(id))
	refuse := func(format string, a ...any) error {
		return fmt.Errorf("%w: the WAL directory %s of standby %d: %s", ErrNotHalfMade, wdir, id, fmt.Sprintf(format, a...))
	}
	st, err := m.lstat(wdir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return refuse("%v", err)
	}
	if filepath.Dir(wdir) != root {
		return refuse("it is not directly below the WAL root %s", root)
	}
	if !st.IsDir() {
		return refuse("it is not a real directory (a link or a file)")
	}
	if pst, err := m.lstat(filepath.Join(wdir, "pg_wal")); err == nil && !pst.IsDir() {
		return refuse("its pg_wal is not a real directory (a link or a file)")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return refuse("%v", err)
	}
	own, err := m.Dir(id)
	if err != nil {
		return refuse("%v", err)
	}
	if _, err := m.lstat(own); err == nil {
		return refuse("an instance directory %s exists", own)
	} else if !errors.Is(err, os.ErrNotExist) {
		return refuse("the instance directory %s cannot be examined: %v", own, err)
	}
	s, err := m.Settings(from)
	if err != nil || !s.WantsWal() || s.WalCluster == "" || s.WalServer == "" || m.absPath(s.WalRoot) != root {
		return refuse("the settings of instance %d do not place the WAL below %s, so the root is not proved to be this server's", from, root)
	}
	if err := m.checkRootMarker(s.WalCluster, s.WalServer); err != nil {
		return refuse("%v", err)
	}
	cl, _, merr := instanceMarkerAt(wdir, id)
	switch {
	case merr == nil && cl != s.WalCluster:
		return refuse("its marker names another cluster")
	case merr != nil && errors.Is(merr, os.ErrNotExist) && dirEmpty(wdir):
		// an empty directory that a try made before its marker was written
	case merr != nil:
		return refuse("its marker is missing or does not name instance %d (%v) and it is not empty", id, merr)
	}
	ents, err := m.readDir(m.root)
	if err != nil {
		return refuse("the instance directories cannot be listed, so no live instance is proved not to use it: %v", err)
	}
	for _, e := range ents {
		// Only integer names are instance directories (Manager.Dir takes an int id, IDs lists by Atoi), so any other name is not one and cannot hold a live pg_wal.
		if n, err := strconv.Atoi(e.Name()); err != nil || n == id {
			continue
		}
		link := filepath.Join(m.root, e.Name(), "pgdata", "pg_wal")
		tgt, err := m.readlink(link)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.EINVAL) {
			continue // no data directory or pg_wal here, or it is not a link: it does not point here
		}
		if err != nil {
			return refuse("the pg_wal of instance %s cannot be read, so it is not proved not to use it: %v", e.Name(), err)
		}
		if t := m.linkTarget(link, tgt); t == wdir || strings.HasPrefix(t, wdir+string(filepath.Separator)) {
			return refuse("the pg_wal of instance %s is a link into it", e.Name())
		}
	}
	if err := os.RemoveAll(wdir); err != nil {
		return fmt.Errorf("instance: removing %s: %w", wdir, err)
	}
	return nil
}
