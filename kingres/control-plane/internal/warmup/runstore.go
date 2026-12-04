// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The rows of a run (kingres_cp.warm_run, warm_run_item, warm_run_relation): written by the task memory.run on the leader, read by the page.

// runLock serialises the starts of runs (a hash of the name; used by nothing else): at most one run is active at a time.
const runLock = int64(0x7761726d72756e31) // "warmrun1"

// The states of a run that are not finished.
const activeRunStates = `('pending', 'running', 'paused')`

// PauseClaimedByLoop is the pause reason of a run whose task the poll loop of the engine claimed (M13).
const PauseClaimedByLoop = "claimedByLoop"

// CreateRun stores the run as pending, with an item for every instance of the plan, in one transaction. A run that is active already is 409
// warmup_run_in_progress; the detail names it.
func (c *Core) CreateRun(ctx context.Context, startedBy string, plan PlannedRun) (int64, error) {
	var id int64
	scope, _ := json.Marshal(plan.Scope)
	err := c.Run(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, runLock); err != nil {
			return err
		}
		var active int64
		err := tx.QueryRow(ctx, `SELECT id FROM kingres_cp.warm_run WHERE state IN `+activeRunStates+` ORDER BY id LIMIT 1`).Scan(&active)
		if err == nil {
			return problem.New(problem.WarmupRunInProgress, fmt.Sprintf("Run %d is still in progress; wait for it, or cancel it.", active))
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO kingres_cp.warm_run (scope, state, started_by) VALUES ($1, 'pending', $2) RETURNING id`, scope, startedBy).Scan(&id); err != nil {
			return err
		}
		for _, it := range plan.Items {
			state, code := "pending", (*string)(nil)
			if it.Skipped != "" {
				c := it.Skipped
				state, code = "skipped", &c
			}
			if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.warm_run_item (run_id, server_id, instance_id, state, relations, cursor, error_code) VALUES ($1, $2, $3, $4, 0, $5, $6)`,
				id, it.ServerID, it.InstanceID, state, it.State.JSON(), code); err != nil {
				return err
			}
		}
		return nil
	})
	return id, err
}

// AttachRunTask records the task of the run.
func (c *Core) AttachRunTask(ctx context.Context, runID, taskID int64) error {
	return c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run SET task_id = $2 WHERE id = $1`, runID, taskID)
		return err
	})
}

// DeleteRun removes a run whose task could not be created (its items go with it).
func (c *Core) DeleteRun(ctx context.Context, runID int64) error {
	return c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.warm_run WHERE id = $1`, runID)
		return err
	})
}

// RunInfo is what the task needs to know of a run.
type RunInfo struct {
	ID          int64
	TaskID      *int64
	State       string
	Paused      bool
	PauseReason *string
	PausedAt    *time.Time
	Scope       RunScope
	StartedBy   string
}

// Active says whether the run is not finished.
func (r RunInfo) Active() bool {
	return r.State == "pending" || r.State == "running" || r.State == "paused"
}

// RunInfo reads a run; 404 for an unknown id.
func (c *Core) RunInfo(ctx context.Context, id int64) (RunInfo, error) {
	var r RunInfo
	var scope []byte
	err := c.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id, task_id, state, paused, pause_reason, paused_at, scope, started_by FROM kingres_cp.warm_run WHERE id = $1`, id).
			Scan(&r.ID, &r.TaskID, &r.State, &r.Paused, &r.PauseReason, &r.PausedAt, &scope, &r.StartedBy)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return r, problem.New(problem.NotFound, "No such run.")
	}
	if err == nil {
		_ = json.Unmarshal(scope, &r.Scope)
	}
	return r, err
}

// SetRunState sets the state of a run; a finished state also sets the end time and ends a pause. code is the error code (or "").
func (c *Core) SetRunState(ctx context.Context, id int64, state, code string) error {
	finished := state == "succeeded" || state == "partial" || state == "failed" || state == "canceled"
	return c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run SET state = $2, error_code = COALESCE(NULLIF($3, ''), error_code),
			finished_at = CASE WHEN $4 THEN now() ELSE finished_at END,
			paused = CASE WHEN $4 THEN false ELSE paused END, paused_at = CASE WHEN $4 THEN NULL ELSE paused_at END,
			pause_reason = CASE WHEN $4 THEN NULL ELSE pause_reason END
			WHERE id = $1 AND state IN `+activeRunStates, id, state, code, finished)
		return err
	})
}

// PauseRun sets the manual pause: every instance waits at its next slice. A finished run is 409 warmup_run_finished; pausing a paused run changes nothing.
func (c *Core) PauseRun(ctx context.Context, id int64) error {
	return c.Run(ctx, func(tx pgx.Tx) error {
		var state string
		if err := tx.QueryRow(ctx, `SELECT state FROM kingres_cp.warm_run WHERE id = $1 FOR UPDATE`, id).Scan(&state); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return problem.New(problem.NotFound, "No such run.")
			}
			return err
		}
		if state != "pending" && state != "running" && state != "paused" {
			return problem.New(problem.WarmupRunFinished, "The run has finished and cannot be paused.")
		}
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run SET paused = true, paused_at = COALESCE(paused_at, now()) WHERE id = $1`, id)
		return err
	})
}

// ClearRunPause ends the manual pause and the pause of a run that the poll loop claimed, and says what the pause was. A finished run is 409
// warmup_run_finished. A run that the loop claimed is set running again; its task is resumed by the caller.
func (c *Core) ClearRunPause(ctx context.Context, id int64) (RunInfo, error) {
	var r RunInfo
	err := c.Run(ctx, func(tx pgx.Tx) error {
		var scope []byte
		if err := tx.QueryRow(ctx, `SELECT id, task_id, state, paused, pause_reason, paused_at, scope, started_by FROM kingres_cp.warm_run WHERE id = $1 FOR UPDATE`, id).
			Scan(&r.ID, &r.TaskID, &r.State, &r.Paused, &r.PauseReason, &r.PausedAt, &scope, &r.StartedBy); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return problem.New(problem.NotFound, "No such run.")
			}
			return err
		}
		if !r.Active() {
			return problem.New(problem.WarmupRunFinished, "The run has finished and cannot be resumed.")
		}
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run SET paused = false, paused_at = NULL, pause_reason = NULL, state = CASE WHEN state = 'paused' THEN 'running' ELSE state END WHERE id = $1`, id)
		return err
	})
	return r, err
}

// MarkClaimedByLoop records that the poll loop of the engine claimed the run's task: the run is paused with that reason, and every item that was running
// is interrupted (so the keeper does not skip those instances). It is the short thing the step does when it finds no marker (design section 9, point 2).
func (c *Core) MarkClaimedByLoop(ctx context.Context, id int64) error {
	return c.Run(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run SET state = 'paused', paused = true, paused_at = COALESCE(paused_at, now()), pause_reason = $2 WHERE id = $1 AND state IN `+activeRunStates, id, PauseClaimedByLoop); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run_item SET state = 'interrupted' WHERE run_id = $1 AND state = 'running'`, id)
		return err
	})
}

// PausedTooLong lists the runs that have been paused for longer than the limit; they end canceled with the detail "paused for too long".
func (c *Core) PausedTooLong(ctx context.Context, limit time.Duration) ([]RunInfo, error) {
	var out []RunInfo
	err := c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, task_id, state, paused, pause_reason, paused_at FROM kingres_cp.warm_run WHERE paused AND state IN `+activeRunStates+` AND paused_at < now() - $1::interval ORDER BY id`,
			fmt.Sprintf("%d seconds", int64(limit.Seconds())))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r RunInfo
			if err := rows.Scan(&r.ID, &r.TaskID, &r.State, &r.Paused, &r.PauseReason, &r.PausedAt); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// StoredItem is an item of a run with its stored state.
type StoredItem struct {
	ServerID   string
	InstanceID int
	State      string
	Item       ItemState
}

// LoadItems reads the items of a run.
func (c *Core) LoadItems(ctx context.Context, runID int64) ([]StoredItem, error) {
	var out []StoredItem
	err := c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT server_id, instance_id, state, cursor FROM kingres_cp.warm_run_item WHERE run_id = $1 ORDER BY server_id, instance_id`, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it StoredItem
			var raw []byte
			if err := rows.Scan(&it.ServerID, &it.InstanceID, &it.State, &raw); err != nil {
				return err
			}
			if it.Item, err = ParseItemState(raw); err != nil {
				return err
			}
			out = append(out, it)
		}
		return rows.Err()
	})
	return out, err
}

// SetItem sets the state of an item; code is the error code (or ""), reason the waiting reason (or ""), st the state to store (nil: unchanged).
func (c *Core) SetItem(ctx context.Context, runID int64, server string, instance int, state, code, reason string, st *ItemState) error {
	var raw []byte
	if st != nil {
		raw = st.JSON()
	}
	return c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run_item SET state = $4, error_code = NULLIF($5, ''), waiting_reason = NULLIF($6, ''), cursor = COALESCE($7::jsonb, cursor)
			WHERE run_id = $1 AND server_id = $2 AND instance_id = $3`, runID, server, instance, state, code, reason, raw)
		return err
	})
}

// SetItemWaiting records the reason an item waits for ("" clears it).
func (c *Core) SetItemWaiting(ctx context.Context, runID int64, server string, instance int, reason string) error {
	return c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run_item SET waiting_reason = NULLIF($4, '') WHERE run_id = $1 AND server_id = $2 AND instance_id = $3`, runID, server, instance, reason)
		return err
	})
}

// maxRunRelations is the number of relation rows kept per run.
const maxRunRelations = 2000

// RecordSlice adds what a slice did to the item and the totals of the run, stores the list of policies still to do, and adds the relations the slice
// worked on (the figures of one relation over several slices are added up; at most 2000 relations are kept per run).
func (c *Core) RecordSlice(ctx context.Context, runID int64, server string, instance int, rep SliceReport, st ItemState) error {
	r := rep.Resp
	reading := rep.Took.Seconds()
	gaveWay := float64(rep.WaitedMillis)/1000 + float64(r.GaveWayMillis)/1000
	return c.Run(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run SET relations = relations + $2, blocks_read = blocks_read + $3, seconds_reading = seconds_reading + $4, chunks = chunks + $5,
			chunks_locked = chunks_locked + $6, chunks_timeout = chunks_timeout + $7, seconds_gave_way = seconds_gave_way + $8 WHERE id = $1`,
			runID, r.Relations, r.BlocksPassed, reading, r.Chunks, r.ChunksLocked, r.ChunksTimeout, gaveWay); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run_item SET relations = relations + $4, blocks_read = blocks_read + $5, millis = millis + $6, skipped_locked = $7, cursor = $8
			WHERE run_id = $1 AND server_id = $2 AND instance_id = $3`, runID, server, instance, r.Relations, r.BlocksPassed, rep.Took.Milliseconds(), rep.SkippedLocked, st.JSON()); err != nil {
			return err
		}
		for _, o := range r.Outcomes {
			tag, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run_relation SET blocks_total = $5, blocks_read = blocks_read + $6, millis = millis + $7, outcome = $8
				WHERE run_id = $1 AND server_id = $2 AND instance_id = $3 AND relation = $4`, runID, server, instance, o.Relation, o.BlocksTotal, o.BlocksRead, o.Millis, relationOutcome(o.Outcome))
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				continue
			}
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.warm_run_relation WHERE run_id = $1`, runID).Scan(&n); err != nil {
				return err
			}
			if n >= maxRunRelations {
				break
			}
			if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.warm_run_relation (run_id, server_id, instance_id, ordinal, relation, kind, blocks_total, blocks_read, millis, outcome)
				VALUES ($1, $2, $3, (SELECT COALESCE(max(ordinal), 0) + 1 FROM kingres_cp.warm_run_relation WHERE run_id = $1 AND server_id = $2 AND instance_id = $3), $4, $5, $6, $7, $8, $9)`,
				runID, server, instance, o.Relation, o.Kind, o.BlocksTotal, o.BlocksRead, o.Millis, relationOutcome(o.Outcome)); err != nil {
				return err
			}
		}
		return nil
	})
}

// relationOutcome maps the outcome of a slice to the values the table allows (a slice that stopped for the deadline or a stop left the relation gaveWay).
func relationOutcome(o string) string {
	switch o {
	case "done", "locked", "changed", "timeout", "conflict", "failed", "gaveWay":
		return o
	}
	return "failed"
}

// FinishFromItems sets the final state of a run from its items: succeeded when every item succeeded and no table was skipped for its lock, failed when
// every item failed, partial otherwise.
func (c *Core) FinishFromItems(ctx context.Context, runID int64) (string, error) {
	state := "succeeded"
	err := c.Run(ctx, func(tx pgx.Tx) error {
		var n, ok, failed, locked int
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE state = 'succeeded'), count(*) FILTER (WHERE state = 'failed'), COALESCE(sum(skipped_locked), 0)::int
			FROM kingres_cp.warm_run_item WHERE run_id = $1`, runID).Scan(&n, &ok, &failed, &locked); err != nil {
			return err
		}
		switch {
		case n > 0 && failed == n:
			state = "failed"
		case ok != n || locked > 0:
			state = "partial"
		}
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run SET state = $2, finished_at = now(), paused = false, paused_at = NULL, pause_reason = NULL WHERE id = $1 AND state IN `+activeRunStates, runID, state)
		return err
	})
	return state, err
}

// CancelItems ends the items that are not finished as canceled.
func (c *Core) CancelItems(ctx context.Context, runID int64) error {
	return c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run_item SET state = 'canceled', waiting_reason = NULL WHERE run_id = $1 AND state IN ('pending', 'running', 'interrupted')`, runID)
		return err
	})
}

// PruneRuns removes the runs that finished more than runRetentionDays ago (their items and relations go with them).
func (c *Core) PruneRuns(ctx context.Context, days int) (int64, error) {
	var n int64
	err := c.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM kingres_cp.warm_run WHERE finished_at IS NOT NULL AND finished_at < now() - make_interval(days => $1)`, days)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// SetRunCode records why a run is being ended (the code stays when the state is set later).
func (c *Core) SetRunCode(ctx context.Context, id int64, code string) error {
	return c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_run SET error_code = $2 WHERE id = $1 AND state IN `+activeRunStates, id, code)
		return err
	})
}

// StopNeeded says whether a change of the settings must stop the slices that run: a part that works was switched off, or the pause of all warming began.
func StopNeeded(before, after Settings, now time.Time) bool {
	for _, p := range []Part{PartManual, PartKeeper} {
		if before.PartEnabled(p) && !after.PartEnabled(p) {
			return true
		}
	}
	return !before.Paused(now) && after.Paused(now)
}
