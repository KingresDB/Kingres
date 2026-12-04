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

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// ErrNotHalfMade means that the directory of a standby id is not proved to be the leftover of a creation that was cut off, so it is neither removed nor reused
// (fail closed): the caller reports it and an operator decides.
var ErrNotHalfMade = errors.New("instance: the directory is not proved to be a half-made standby")

// RemoveHalfMadeStandby removes the directory of standby id when it is proved to be what a creation of the standby (InitStandby) left behind when the process
// ended in the middle of it, before the instance had a valid marker. Exists does not see such a directory, so nothing else removes it and InitStandby refuses
// it with ErrExists on every try. It returns false and no error when there is no directory. It never touches a directory that has a valid marker (an
// instance of ours: its removal is Remove, under the proof of the caller), and it refuses (ErrNotHalfMade) unless all of this holds:
//   - the id is a standby id, and the directory is a real directory, not a link;
//   - the marker is absent, or is a regular file that is not a marker at all (a cut-off write): one that parses as a marker, of any node, is a real one;
//   - there is no postmaster.pid in the data directory, which is not a link (a stale file is refused as well: it says an instance lived there);
//   - the role file is absent, or valid and says standby;
//   - and the data is a copy of ours that no registration can need: there is no data directory yet, or the mark of an unfinished copy is there (written
//     before the first byte of the copy), or the role file says standby and standby.signal is there (a standby whose removal was cut off).
//
// A leftover WAL directory of the standby below the WAL root is removed after it, under its own proofs (removeLeftoverStandbyWal); when those fail the error names the path.
//
// The caller holds the lock of the lifecycle and has checked that the standby has no complete record of its own.
func (m *Manager) RemoveHalfMadeStandby(id int) (bool, error) {
	dir, err := m.Dir(id)
	if err != nil {
		return false, err
	}
	if !IsStandbyDirID(id) {
		return false, fmt.Errorf("%w: %d is not a standby id", ErrNotHalfMade, id)
	}
	st, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, m.removeLeftoverStandbyWal(id) // the end of the process after the WAL directory was made and before the instance directory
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
		if tgt, err := os.Readlink(filepath.Join(data, "pg_wal")); err == nil && m.WalRootDir() != "" && filepath.Clean(tgt) != filepath.Join(m.walDirOf(id), "pg_wal") {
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
	if err := os.RemoveAll(dir); err != nil {
		return false, fmt.Errorf("instance: removing %s: %w", dir, err)
	}
	if sock, err := m.SocketDir(id); err == nil && m.sockBase != "" {
		_ = os.RemoveAll(sock)
	}
	return true, m.removeLeftoverStandbyWal(id)
}

// removeLeftoverStandbyWal removes the directory of the WAL of standby id below the WAL root (<root>/<id>) that a creation which was cut off left behind
// (the end of the process after prepareWal, or a SIGKILL of pg_basebackup that wrote into it): prepareWal refuses a pg_wal that is not empty, so without it
// every try fails again. It is called with the instance directory of id gone (removed by RemoveHalfMadeStandby, or never made), and it removes the directory
// only when all of this holds, and otherwise refuses with ErrNotHalfMade naming the path (the directory is left):
//   - there is none: nothing to do;
//   - it is a real directory, not a link, directly below the configured root (not a path that leaves it), and so is its pg_wal when it exists;
//   - the root marker is readable and names a cluster, and the instance marker of the directory names this instance id and that cluster; a directory
//     with no instance marker is removed only when it is empty;
//   - no other instance directory of this server has a pg_wal that is a link into it, and no instance directory of id is left (a complete instance of id
//     would have its pg_wal linked here).
func (m *Manager) removeLeftoverStandbyWal(id int) error {
	root := filepath.Clean(m.WalRootDir())
	wdir := m.walDirOf(id)
	refuse := func(format string, a ...any) error {
		return fmt.Errorf("%w: the WAL directory %s of standby %d: %s", ErrNotHalfMade, wdir, id, fmt.Sprintf(format, a...))
	}
	st, err := os.Lstat(wdir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return refuse("%v", err)
	}
	if filepath.Dir(filepath.Clean(wdir)) != root {
		return refuse("it is not directly below the WAL root %s", root)
	}
	if !st.IsDir() {
		return refuse("it is not a real directory (a link or a file)")
	}
	if pst, err := os.Lstat(filepath.Join(wdir, "pg_wal")); err == nil && !pst.IsDir() {
		return refuse("its pg_wal is not a real directory (a link or a file)")
	}
	own, err := m.Dir(id)
	if err != nil {
		return refuse("%v", err)
	}
	if _, err := os.Lstat(own); err == nil {
		return refuse("an instance directory %s exists", own)
	}
	rb, err := os.ReadFile(filepath.Join(root, walcheck.RootMarker)) //nolint:gosec // fixed name below the WAL root
	if err != nil {
		return refuse("the root marker is not readable, so it is not proved to belong to this cluster")
	}
	rootCluster := ""
	for _, f := range strings.Fields(string(rb)) {
		if v, ok := strings.CutPrefix(f, "cluster="); ok {
			rootCluster = v
		}
	}
	if rootCluster == "" {
		return refuse("the root marker names no cluster")
	}
	cl, _, merr := instanceMarkerAt(wdir, id)
	switch {
	case merr == nil && cl != rootCluster:
		return refuse("its marker names another cluster")
	case merr != nil && errors.Is(merr, os.ErrNotExist) && dirEmpty(wdir):
		// an empty directory that a try made before its marker was written
	case merr != nil:
		return refuse("its marker is missing or does not name instance %d (%v) and it is not empty", id, merr)
	}
	ents, _ := os.ReadDir(m.root)
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err != nil || n == id {
			continue
		}
		if tgt, err := os.Readlink(filepath.Join(m.root, e.Name(), "pgdata", "pg_wal")); err == nil {
			if t := filepath.Clean(tgt); t == filepath.Join(wdir, "pg_wal") || t == wdir || strings.HasPrefix(t, wdir+string(filepath.Separator)) {
				return refuse("the pg_wal of instance %s is a link into it", e.Name())
			}
		}
	}
	if err := os.RemoveAll(wdir); err != nil {
		return fmt.Errorf("instance: removing %s: %w", wdir, err)
	}
	return nil
}
