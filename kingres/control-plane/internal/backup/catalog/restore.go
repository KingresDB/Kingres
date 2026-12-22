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

// Restore is a row of backup_restore: one restore of any kind, from the plan that was confirmed to the report.
type Restore struct {
	ID            int64
	TaskID        *int64
	Kind          string
	Target        json.RawMessage
	Plan          json.RawMessage
	ConfirmDigest *string
	State         string
	StartedAt     *time.Time
	FinishedAt    *time.Time
	Result        json.RawMessage
	CreatedAt     time.Time
	Actor         string
}

const restoreCols = `id, task_id, kind, target, plan, confirm_digest, state, started_at, finished_at, result, created_at, actor`

func scanRestore(r pgx.Row) (Restore, error) {
	var x Restore
	err := r.Scan(&x.ID, &x.TaskID, &x.Kind, &x.Target, &x.Plan, &x.ConfirmDigest, &x.State, &x.StartedAt, &x.FinishedAt, &x.Result, &x.CreatedAt, &x.Actor)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, ErrNotFound
	}
	return x, err
}

// CreateRestore records a restore that is about to start, with the request (target) and the plan that the digest confirmed. The state is "planned" until the task
// takes it.
func CreateRestore(ctx context.Context, db DB, kind string, target, plan any, digest, actor string) (Restore, error) {
	t, err := json.Marshal(target)
	if err != nil {
		return Restore{}, err
	}
	p, err := json.Marshal(plan)
	if err != nil {
		return Restore{}, err
	}
	return scanRestore(db.QueryRow(ctx, `INSERT INTO kingres_cp.backup_restore (kind, target, plan, confirm_digest, actor) VALUES ($1, $2::jsonb, $3::jsonb, $4, $5) RETURNING `+restoreCols,
		kind, string(t), string(p), digest, actor))
}

// GetRestore reads one restore.
func GetRestore(ctx context.Context, db DB, id int64) (Restore, error) {
	return scanRestore(db.QueryRow(ctx, `SELECT `+restoreCols+` FROM kingres_cp.backup_restore WHERE id = $1`, id))
}

// ListRestores reads the restores, newest first.
func ListRestores(ctx context.Context, db DB) ([]Restore, error) {
	rows, err := db.Query(ctx, `SELECT `+restoreCols+` FROM kingres_cp.backup_restore ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Restore
	for rows.Next() {
		x, err := scanRestore(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// SetRestoreTask records the task that runs a restore.
func SetRestoreTask(ctx context.Context, db DB, id, taskID int64) error {
	_, err := db.Exec(ctx, `UPDATE kingres_cp.backup_restore SET task_id = $2, updated_at = now() WHERE id = $1`, id, taskID)
	return err
}

// StartRestoreRow marks a restore as running.
func StartRestoreRow(ctx context.Context, db DB, id int64) error {
	_, err := db.Exec(ctx, `UPDATE kingres_cp.backup_restore SET state = 'running', started_at = COALESCE(started_at, now()), updated_at = now() WHERE id = $1`, id)
	return err
}

// FinishRestore records the end of a restore: state is "completed", "failed" or "canceled", and result the report (or the reason).
func FinishRestore(ctx context.Context, db DB, id int64, state string, result any) error {
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `UPDATE kingres_cp.backup_restore SET state = $2, result = $3::jsonb, finished_at = CASE WHEN state = $2 AND finished_at IS NOT NULL THEN finished_at ELSE now() END, updated_at = now() WHERE id = $1`, id, state, string(b))
	return err
}

// OpenRestores reads the restores that have not ended (planned or running), newest first.
func OpenRestores(ctx context.Context, db DB) ([]Restore, error) {
	all, err := ListRestores(ctx, db)
	if err != nil {
		return nil, err
	}
	var out []Restore
	for _, r := range all {
		if r.State == "planned" || r.State == "running" {
			out = append(out, r)
		}
	}
	return out, nil
}
