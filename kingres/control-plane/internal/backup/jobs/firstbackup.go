// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
)

// The first full backup after a restore cannot be started by the restore itself: a backup.run is refused while a backup.restore.cluster or backup.restore.instance is
// active (the exclusion of migration 0054, KX013), so the call that the restore made as its last step was refused every time and no backup was taken. The restore records
// that the backup is owed (firstBackupPending in its report) and StartFirstBackups, which kingresd runs on the manager leader, starts it once the restore's task has
// ended.

// firstBackupGiveUp is how long a backup that cannot be started is owed before the report says so for good (the switch of the backup off, for one).
const firstBackupGiveUp = 24 * time.Hour

// firstBackupAwaited is how the note of a restore begins while it owes the backup; the note is taken away once the backup has started.
const firstBackupAwaited = "The first full backup after the restore starts by itself"

const firstBackupNotYet = firstBackupAwaited + " once the restore has ended. Until it is complete %s cannot be restored to a point before this restore."

// startedFirstBackup returns the id of the backup task that was started for the restore, 0 when there is none.
func (t *Tasks) startedFirstBackup(ctx context.Context, actor string, since time.Time) (id int64, err error) {
	err = t.Sys(ctx, func(c *pgx.Conn) error {
		err := c.QueryRow(ctx, `SELECT id FROM kingres_cp.task WHERE kind = $1 AND created_by = $2 AND created_at >= $3 ORDER BY id LIMIT 1`, KindRun, actor, since).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return id, err
}

// StartFirstBackups starts the backups that completed restores still owe and returns the ids of the tasks. A start that is refused (another task in the way) is tried
// again at the next call.
func (t *Tasks) StartFirstBackups(ctx context.Context) ([]int64, error) {
	if t.Hooks == nil {
		return nil, nil
	}
	var rows []catalog.Restore
	if err := t.Sys(ctx, func(c *pgx.Conn) (err error) {
		rows, err = catalog.ListRestores(ctx, c)
		return err
	}); err != nil {
		return nil, fmt.Errorf("reading the restores: %w", err)
	}
	var started []int64
	var first error
	for _, r := range rows {
		if r.State != "completed" {
			continue
		}
		// the values stay as they are written: a report holds numbers that a float64 does not
		var doc map[string]json.RawMessage
		if json.Unmarshal(r.Result, &doc) != nil || string(doc["firstBackupPending"]) != "true" {
			continue
		}
		var notes []string
		if raw := doc["notes"]; raw != nil {
			if err := json.Unmarshal(raw, &notes); err != nil {
				continue
			}
		}
		var groups struct {
			Groups []int `json:"groups"` // a cluster restore
			Group  int   `json:"group"`  // the restore of one instance
		}
		if err := json.Unmarshal(r.Result, &groups); err != nil {
			continue
		}
		if len(groups.Groups) == 0 {
			groups.Groups = []int{groups.Group}
		}
		actor := "restore:" + strconv.FormatInt(r.ID, 10)
		// the task may be there already: the record of it in the report failed the last time, and there must not be a second backup
		id, err := t.startedFirstBackup(ctx, actor, r.CreatedAt)
		if err != nil {
			return started, fmt.Errorf("looking for the first backup of restore %d: %w", r.ID, err)
		}
		if id == 0 {
			id, err = t.Hooks.FirstBackup(ctx, groups.Groups, actor)
		}
		notes = slices.DeleteFunc(notes, func(n string) bool { return strings.HasPrefix(n, firstBackupAwaited) })
		switch {
		case err == nil:
			doc["firstBackupTask"] = json.RawMessage(strconv.FormatInt(id, 10))
			started = append(started, id)
		case r.FinishedAt != nil && t.now().Sub(*r.FinishedAt) > firstBackupGiveUp:
			notes = append(notes, "The first full backup after the restore did not start: "+err.Error()+". Start a full backup by hand.")
		default:
			if first == nil {
				first = fmt.Errorf("starting the first backup after restore %d: %w", r.ID, err)
			}
			continue
		}
		delete(doc, "firstBackupPending")
		delete(doc, "notes")
		if len(notes) > 0 {
			b, err := json.Marshal(notes)
			if err != nil {
				return started, err
			}
			doc["notes"] = b
		}
		if err := t.Sys(ctx, func(c *pgx.Conn) error { return catalog.FinishRestore(ctx, c, r.ID, r.State, doc) }); err != nil {
			return started, fmt.Errorf("recording the first backup of restore %d: %w", r.ID, err)
		}
	}
	return started, first
}
