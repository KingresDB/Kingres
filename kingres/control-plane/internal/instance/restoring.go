// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// RestoringFile is the mark in an instance directory that a restore has the instance (design 13.2 step 5): the instance is stopped and no start of the supervisor, of a
// failover or of an operator brings it up, whoever asks and after however many restarts of kingresd, until the restore that put the mark ends and removes it. Only the
// restore itself starts the instance (StartWithOptions).
const RestoringFile = "kingres-restoring"

// ErrRestoring is the refusal of a start while a restore has the instance.
var ErrRestoring = errors.New("instance: a restore has this instance: it is started by the restore only")

type restoreStartKey struct{}

// SetRestoring puts the mark of restore restoreID on the instance. A mark of the same restore is written again; the mark of another restore is not overwritten.
func (m *Manager) SetRestoring(id int, restoreID int64) error {
	dir, err := m.Dir(id)
	if err != nil {
		return err
	}
	if cur, ok := m.Restoring(id); ok && cur != restoreID {
		return errors.New("instance: another restore has this instance")
	}
	return writeAtomic(filepath.Join(dir, RestoringFile), []byte(strconv.FormatInt(restoreID, 10)+"\n"))
}

// ClearRestoring removes the mark of the restore; the mark of another restore is left. An absent mark is not an error.
func (m *Manager) ClearRestoring(id int, restoreID int64) error {
	dir, err := m.Dir(id)
	if err != nil {
		return err
	}
	cur, ok := m.Restoring(id)
	if !ok {
		return nil
	}
	if cur != restoreID && cur != 0 {
		return errors.New("instance: the mark is another restore's")
	}
	if err := os.Remove(filepath.Join(dir, RestoringFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Restoring reports whether a restore has the instance and which one. A mark that cannot be read counts as a mark (restore 0): a fence that a damaged file removes is no
// fence.
func (m *Manager) Restoring(id int) (restoreID int64, ok bool) {
	dir, err := m.Dir(id)
	if err != nil {
		return 0, false
	}
	b, err := os.ReadFile(filepath.Join(dir, RestoringFile)) //nolint:gosec // below the manager root
	if errors.Is(err, os.ErrNotExist) {
		return 0, false
	}
	if err != nil {
		return 0, true
	}
	n, perr := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if perr != nil {
		return 0, true
	}
	return n, true
}

func startedByRestore(ctx context.Context) bool {
	v, _ := ctx.Value(restoreStartKey{}).(bool)
	return v
}
