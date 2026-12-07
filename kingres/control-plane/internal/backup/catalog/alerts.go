// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog

import (
	"context"
	"time"
)

// ScheduleBaseline is the time from which a schedule is overdue: when the newest complete run that it started finished, and when the schedule was made when it has none.
func ScheduleBaseline(ctx context.Context, db DB, scheduleID int64) (time.Time, error) {
	var t time.Time
	err := db.QueryRow(ctx, `SELECT coalesce((SELECT max(finished_at) FROM kingres_cp.backup_run WHERE schedule_id = $1 AND state = 'complete'),
		(SELECT created_at FROM kingres_cp.backup_schedule WHERE id = $1))`, scheduleID).Scan(&t)
	return t, err
}

// LineageVerification is what the alert noVerifiedBackup reads of a lineage: when it was last verified, and when its first backup was complete.
type LineageVerification struct {
	LineageID int64
	GroupID   int
	// FirstBackupAt is when the oldest backup that is still there was made; LastVerifiedAt when the newest verification passed (nil: never).
	FirstBackupAt  time.Time
	LastVerifiedAt *time.Time
}

// LineageVerifications lists the lineages that have a backup (complete, verified or failed its verification) and what is known of their verification.
func LineageVerifications(ctx context.Context, db DB) ([]LineageVerification, error) {
	rows, err := db.Query(ctx, `SELECT l.id, l.group_id, min(b.created_at), max(b.verified_at)
		FROM kingres_cp.backup_lineage l JOIN kingres_cp.backup_backup b ON b.lineage_id = l.id
		WHERE b.state IN ('complete', 'verifying', 'verified', 'verify_failed') GROUP BY l.id, l.group_id ORDER BY l.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LineageVerification
	for rows.Next() {
		var v LineageVerification
		if err := rows.Scan(&v.LineageID, &v.GroupID, &v.FirstBackupAt, &v.LastVerifiedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// RestoreTask is a task of a restore that is not over.
type RestoreTask struct {
	ID    int64
	Kind  string
	State string
}

// ActiveRestoreTasks lists the tasks of the four kinds of restore that are running or paused. A paused one is a committed restore that stopped at a failed step (a restore
// pauses only after its point of no return).
func ActiveRestoreTasks(ctx context.Context, db DB) ([]RestoreTask, error) {
	rows, err := db.Query(ctx, `SELECT id, kind, state FROM kingres_cp.task
		WHERE kind IN ('backup.restore.cluster', 'backup.restore.instance', 'backup.restore.database', 'backup.restore.table') AND state IN ('running', 'paused') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RestoreTask
	for rows.Next() {
		var t RestoreTask
		if err := rows.Scan(&t.ID, &t.Kind, &t.State); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
