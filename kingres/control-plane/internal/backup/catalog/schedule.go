// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Schedule is a row of backup_schedule (design 6.1 and 11.1).
type Schedule struct {
	ID           int64
	Name         string
	Enabled      bool
	Cron         string
	Timezone     string
	Kind         string // full, incremental, restorePoint, expire
	RepositoryID *int64
	Options      json.RawMessage
	NextRunAt    *time.Time
	LastRunAt    *time.Time
	LastRunID    *int64
	LastSkip     string
	LastSkipAt   *time.Time
}

const scheduleCols = `id, name, enabled, cron, timezone, kind, repository_id, options, next_run_at, last_run_at, last_run_id, last_skip, last_skip_at`

func scanSchedule(r pgx.Row) (Schedule, error) {
	var s Schedule
	err := r.Scan(&s.ID, &s.Name, &s.Enabled, &s.Cron, &s.Timezone, &s.Kind, &s.RepositoryID, &s.Options, &s.NextRunAt, &s.LastRunAt, &s.LastRunID, &s.LastSkip, &s.LastSkipAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

// CreateSchedule inserts a schedule; next is the first time it is due (nil while it is disabled).
func CreateSchedule(ctx context.Context, db DB, s Schedule, actor string) (Schedule, error) {
	if len(s.Options) == 0 {
		s.Options = json.RawMessage(`{}`)
	}
	return scanSchedule(db.QueryRow(ctx, `INSERT INTO kingres_cp.backup_schedule (name, enabled, cron, timezone, kind, repository_id, options, next_run_at, actor)
		VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9) RETURNING `+scheduleCols,
		s.Name, s.Enabled, s.Cron, s.Timezone, s.Kind, s.RepositoryID, string(s.Options), s.NextRunAt, actor))
}

// UpdateSchedule replaces the fields an administrator edits (the whole of them) and sets the next time; the last-run fields stay.
func UpdateSchedule(ctx context.Context, db DB, s Schedule, actor string) (Schedule, error) {
	if len(s.Options) == 0 {
		s.Options = json.RawMessage(`{}`)
	}
	return scanSchedule(db.QueryRow(ctx, `UPDATE kingres_cp.backup_schedule SET name = $2, enabled = $3, cron = $4, timezone = $5, kind = $6, repository_id = $7,
		options = $8::jsonb, next_run_at = $9, actor = $10, updated_at = now() WHERE id = $1 RETURNING `+scheduleCols,
		s.ID, s.Name, s.Enabled, s.Cron, s.Timezone, s.Kind, s.RepositoryID, string(s.Options), s.NextRunAt, actor))
}

// GetSchedule reads one schedule.
func GetSchedule(ctx context.Context, db DB, id int64) (Schedule, error) {
	return scanSchedule(db.QueryRow(ctx, `SELECT `+scheduleCols+` FROM kingres_cp.backup_schedule WHERE id = $1`, id))
}

// ListSchedules reads every schedule, by id.
func ListSchedules(ctx context.Context, db DB) ([]Schedule, error) {
	rows, err := db.Query(ctx, `SELECT `+scheduleCols+` FROM kingres_cp.backup_schedule ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Schedule
	for rows.Next() {
		s, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// DeleteSchedule removes a schedule.
func DeleteSchedule(ctx context.Context, db DB, id int64) error {
	tag, err := db.Exec(ctx, `DELETE FROM kingres_cp.backup_schedule WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ClaimSchedule moves a schedule that is due to its next time in one statement and reports whether this caller moved it: of two ticks that read the same due row
// (two leaders for a moment) only one gets true, so that a due time starts at most one task. A time in the future or a row that another tick moved gives false.
func ClaimSchedule(ctx context.Context, db DB, id int64, due, next time.Time) (bool, error) {
	tag, err := db.Exec(ctx, `UPDATE kingres_cp.backup_schedule SET next_run_at = $3, updated_at = now() WHERE id = $1 AND enabled AND next_run_at = $2`, id, due, next)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// SetNextRun sets the first due time of a schedule that has none (a new one, or one that was enabled again).
func SetNextRun(ctx context.Context, db DB, id int64, next time.Time) error {
	_, err := db.Exec(ctx, `UPDATE kingres_cp.backup_schedule SET next_run_at = $2, updated_at = now() WHERE id = $1`, id, next)
	return err
}

// RecordScheduleStart records that a due time started the task with the run (or the task) named; it clears the last skip.
func RecordScheduleStart(ctx context.Context, db DB, id int64, at time.Time, taskID int64) error {
	_, err := db.Exec(ctx, `UPDATE kingres_cp.backup_schedule SET last_run_at = $2, last_run_id = $3, last_skip = '', last_skip_at = NULL, updated_at = now() WHERE id = $1`, id, at, taskID)
	return err
}

// RecordScheduleSkip records why a due time did not start a task.
func RecordScheduleSkip(ctx context.Context, db DB, id int64, at time.Time, reason string) error {
	_, err := db.Exec(ctx, `UPDATE kingres_cp.backup_schedule SET last_skip = $3, last_skip_at = $2, updated_at = now() WHERE id = $1`, id, at, reason)
	return err
}
