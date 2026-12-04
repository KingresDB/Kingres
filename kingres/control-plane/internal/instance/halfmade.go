// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
		return false, nil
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
	return true, nil
}
