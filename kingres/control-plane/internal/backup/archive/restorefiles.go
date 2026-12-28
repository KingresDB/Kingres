// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

// The state files of restores (<data-dir>/backup/restores). Every restored instance has a file of its own, <restore>-<instance>.json: one server can hold the primaries of
// several groups, and each of them replays the WAL of its own lineage. Releases 0.5.0 to 0.5.6 wrote one file <restore>.json for all of them, so that the last group won; that
// name is still read for a restore that such a release started (its command line has no --instance). A scratch restore (verification, restore of a table or of a database)
// takes a number of its own, from scratchFirstID on, and records its scratch directory.

// scratchFirstID is the first number of a scratch restore; the ids of restores of the catalogue stay far below it.
const scratchFirstID = 1 << 30

// restoreFileRE is the name of a state file of a restore: the restore and, for a restored instance, the instance.
var restoreFileRE = regexp.MustCompile(`^([0-9]+)(?:-([0-9]+))?\.json$`)

// RestoreStatePath is the path of the state file of the restored instance of a restore; instance 0 is the file without an instance (a scratch restore, or a restore that was
// started by a release up to 0.5.6).
func RestoreStatePath(dataDir string, restore, instance int) string {
	if instance <= 0 {
		return StatePath(dataDir, true, restore)
	}
	return filepath.Join(dataDir, "backup", "restores", fmt.Sprintf("%d-%d.json", restore, instance))
}

// ClaimScratchState writes st as the state file of a new scratch restore and returns its number, which no other restore of this server has.
func ClaimScratchState(dataDir string, st State) (int, error) {
	if err := os.MkdirAll(filepath.Dir(StatePath(dataDir, true, 0)), 0o700); err != nil {
		return 0, err
	}
	for range 16 {
		var b [4]byte
		if _, err := rand.Read(b[:]); err != nil {
			return 0, err
		}
		id := scratchFirstID + int(binary.BigEndian.Uint32(b[:])%scratchFirstID)
		p := StatePath(dataDir, true, id)
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // below the data directory of kingresd
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if err := f.Close(); err != nil {
			return 0, err
		}
		st.Instance = id
		if err := WriteState(p, st); err != nil {
			_ = os.Remove(p)
			return 0, err
		}
		return id, nil
	}
	return 0, errors.New("no free number for the state file of a scratch restore")
}

// restoreFiles lists the state files of restores with the number of their restore.
func restoreFiles(dataDir string) (map[string]int64, error) {
	dir := filepath.Dir(StatePath(dataDir, true, 0))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, e := range entries {
		m := restoreFileRE.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		if id, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			out[filepath.Join(dir, e.Name())] = id
		}
	}
	return out, nil
}

// RemoveRestoreStates removes the state files of a restore that has ended (finished, rolled back or given up), of every instance.
func RemoveRestoreStates(dataDir string, restore int64) error {
	files, err := restoreFiles(dataDir)
	if err != nil {
		return err
	}
	var errs []error
	for p, id := range files {
		if id == restore {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// SweepRestoreStates removes what restores left behind: the file of a scratch restore whose scratch directory is gone and, when no restore of a cluster or of an instance is
// under way on this server (underWay false: no marker), every file of such a restore (releases up to 0.5.6 never removed them, and a crash can leave one). It is called at the
// start of kingresd and after a scratch directory was removed. It returns the number of files it removed.
func SweepRestoreStates(dataDir string, underWay bool) (int, error) {
	files, err := restoreFiles(dataDir)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for p := range files {
		st, rerr := ReadState(p)
		// a number below scratchFirstID can still be that of a scratch restore of an older release: it has no directory recorded and goes with the rest
		if rerr == nil && st.ScratchDir != "" {
			if _, err := os.Stat(st.ScratchDir); !errors.Is(err, os.ErrNotExist) {
				continue
			}
		} else if underWay || (rerr != nil && files[p] >= scratchFirstID) {
			// a number being claimed right now is an empty file for a moment
			continue
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}
