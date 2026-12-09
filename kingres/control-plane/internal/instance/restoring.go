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
// restore itself starts the instance (StartWithOptions), with one exception: once the restore has promoted the instance (MarkRestoringPromoted) the data directory is
// the restored primary's, with the archive held and the clients held out, and its start is the start of any primary. The steps of the restore that follow need the system
// database, which is the instance of the map group: when a lease loss stops that instance, only the HA path can bring it back.
const RestoringFile = "kingres-restoring"

// promotedWord follows the id of the restore in a mark whose instance the restore has promoted (MarkRestoringPromoted).
const promotedWord = "promoted"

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
	if cur, ok := m.Restoring(id); ok && cur == restoreID && m.RestoringPromoted(id) {
		return nil // a step that is repeated must not take the promotion back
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
	f := strings.Fields(string(b))
	if len(f) == 0 || len(f) > 2 || (len(f) == 2 && f[1] != promotedWord) {
		return 0, true
	}
	n, perr := strconv.ParseInt(f[0], 10, 64)
	if perr != nil {
		return 0, true
	}
	return n, true
}

func startedByRestore(ctx context.Context) bool {
	v, _ := ctx.Value(restoreStartKey{}).(bool)
	return v
}

// MarkRestoringPromoted records in the mark of restore restoreID that the restore has promoted the instance: from then on the instance may be started by the HA path (a
// lease that is won again after a loss, a failover, the supervisor), because it is the restored primary and not an instance of which nothing is known. It is durable (the mark
// file is rewritten atomically), repeatable, and needs the mark of the same restore.
func (m *Manager) MarkRestoringPromoted(id int, restoreID int64) error {
	dir, err := m.Dir(id)
	if err != nil {
		return err
	}
	if cur, ok := m.Restoring(id); !ok || cur != restoreID {
		return errors.New("instance: the instance has no mark of this restore to record the promotion in")
	}
	return writeAtomic(filepath.Join(dir, RestoringFile), []byte(strconv.FormatInt(restoreID, 10)+" "+promotedWord+"\n"))
}

// RestoringPromoted reports whether the mark of the instance says that its restore has promoted it. A mark that cannot be read says no.
func (m *Manager) RestoringPromoted(id int) bool {
	dir, err := m.Dir(id)
	if err != nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dir, RestoringFile)) //nolint:gosec // below the manager root
	if err != nil {
		return false
	}
	f := strings.Fields(string(b))
	if len(f) != 2 || f[1] != promotedWord {
		return false
	}
	_, perr := strconv.ParseInt(f[0], 10, 64)
	return perr == nil
}
