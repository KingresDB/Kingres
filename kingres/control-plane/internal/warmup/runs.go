// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

// RunTotals are the totals of a run.
type RunTotals struct {
	Relations      int64   `json:"relations"`
	BlocksRead     int64   `json:"blocksRead"`
	SecondsReading float64 `json:"secondsReading"`
	Chunks         int64   `json:"chunks"`
	ChunksLocked   int64   `json:"chunksLocked"`
	ChunksTimeout  int64   `json:"chunksTimeout"`
	SecondsGaveWay float64 `json:"secondsGaveWay"`
}

// RunItem is the part of a run on one instance.
type RunItem struct {
	ServerID      string  `json:"serverId"`
	InstanceID    int     `json:"instanceId"`
	State         string  `json:"state"`
	Relations     int     `json:"relations"`
	BlocksRead    int64   `json:"blocksRead"`
	Millis        int64   `json:"millis"`
	SkippedLocked int     `json:"skippedLocked"`
	WaitingReason *string `json:"waitingReason"`
	ErrorCode     *string `json:"errorCode"`
}

// RunRelation is one relation of a run.
type RunRelation struct {
	ServerID    string `json:"serverId"`
	InstanceID  int    `json:"instanceId"`
	Relation    string `json:"relation"`
	Kind        string `json:"kind"`
	BlocksTotal int64  `json:"blocksTotal"`
	BlocksRead  int64  `json:"blocksRead"`
	Millis      int64  `json:"millis"`
	Outcome     string `json:"outcome"`
}

// Run is a warm-up run (schema WarmupRun). Relations is null in a list.
type Run struct {
	ID          int64          `json:"id"`
	TaskID      *int64         `json:"taskId"`
	State       string         `json:"state"`
	Paused      bool           `json:"paused"`
	PauseReason *string        `json:"pauseReason"`
	StartedBy   string         `json:"startedBy"`
	StartedAt   time.Time      `json:"startedAt"`
	FinishedAt  *time.Time     `json:"finishedAt"`
	Totals      RunTotals      `json:"totals"`
	Items       []RunItem      `json:"items"`
	Relations   *[]RunRelation `json:"relations"`
}

// RunPage is a page of runs.
type RunPage struct {
	Items      []Run   `json:"items"`
	NextCursor *string `json:"nextCursor"`
}

const runColumns = `id, task_id, state, paused, pause_reason, started_by, started_at, finished_at, relations, blocks_read, seconds_reading, chunks, chunks_locked, chunks_timeout, seconds_gave_way`

func scanRun(row pgx.Row) (Run, error) {
	var r Run
	err := row.Scan(&r.ID, &r.TaskID, &r.State, &r.Paused, &r.PauseReason, &r.StartedBy, &r.StartedAt, &r.FinishedAt, &r.Totals.Relations, &r.Totals.BlocksRead,
		&r.Totals.SecondsReading, &r.Totals.Chunks, &r.Totals.ChunksLocked, &r.Totals.ChunksTimeout, &r.Totals.SecondsGaveWay)
	r.Items = []RunItem{}
	return r, err
}

// Runs lists the runs, newest first; state filters.
func (c *Core) Runs(ctx context.Context, state string, pg store.Page) (RunPage, error) {
	before, present, err := store.DecodeKey(pg.Cursor)
	if err != nil {
		return RunPage{}, problem.Validation("The cursor is invalid.", problem.FieldError{Field: "cursor", Message: "is not a cursor of this list", Code: "invalid"})
	}
	if !present {
		before = 1<<62 - 1
	}
	out := RunPage{Items: []Run{}}
	err = c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+runColumns+` FROM kingres_cp.warm_run WHERE id < $1 AND ($2 = '' OR state = $2) ORDER BY id DESC LIMIT $3`, before, state, pg.Limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanRun(rows)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, r)
		}
		return rows.Err()
	})
	if err != nil {
		return RunPage{}, err
	}
	if len(out.Items) > pg.Limit {
		out.Items = out.Items[:pg.Limit]
		n := store.EncodeKey(out.Items[len(out.Items)-1].ID)
		out.NextCursor = &n
	}
	return out, nil
}

// GetRun reads one run with its items and the first 2000 relations; 404 for an unknown id.
func (c *Core) GetRun(ctx context.Context, id int64) (Run, error) {
	var out Run
	err := c.Run(ctx, func(tx pgx.Tx) error {
		r, err := scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM kingres_cp.warm_run WHERE id = $1`, id))
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT server_id, instance_id, state, relations, blocks_read, millis, skipped_locked, waiting_reason, error_code
			FROM kingres_cp.warm_run_item WHERE run_id = $1 ORDER BY server_id, instance_id`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var it RunItem
			if err := rows.Scan(&it.ServerID, &it.InstanceID, &it.State, &it.Relations, &it.BlocksRead, &it.Millis, &it.SkippedLocked, &it.WaitingReason, &it.ErrorCode); err != nil {
				rows.Close()
				return err
			}
			r.Items = append(r.Items, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rel := []RunRelation{}
		rr, err := tx.Query(ctx, `SELECT server_id, instance_id, relation, kind, blocks_total, blocks_read, millis, outcome
			FROM kingres_cp.warm_run_relation WHERE run_id = $1 ORDER BY server_id, instance_id, ordinal LIMIT 2000`, id)
		if err != nil {
			return err
		}
		defer rr.Close()
		for rr.Next() {
			var x RunRelation
			if err := rr.Scan(&x.ServerID, &x.InstanceID, &x.Relation, &x.Kind, &x.BlocksTotal, &x.BlocksRead, &x.Millis, &x.Outcome); err != nil {
				return err
			}
			rel = append(rel, x)
		}
		if err := rr.Err(); err != nil {
			return err
		}
		r.Relations = &rel
		out = r
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, problem.New(problem.NotFound, "No such run.")
	}
	return out, err
}
