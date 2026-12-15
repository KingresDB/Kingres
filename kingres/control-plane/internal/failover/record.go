// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// MapRecord is what the bootstrap of the map group knows when the system database is writable again (design 3.4, B7): the
// task of the failover is recorded with the steps of group 0 up to F7 done and the later ones pending, and the report rows are
// written from the journal.
type MapRecord struct {
	// JournalID names the bootstrap; a second call with the same id changes nothing and returns the same task.
	JournalID     string
	Input         Input // Mode hard, ServerID the old leader's server, Groups from the new catalog (group 0 first)
	OldNode       int32
	NewNode       int32
	NewServer     string
	ChosenStandby int64
	TermBefore    int64
	TermAfter     int64
	Timeline      int64
	Decision      []byte
	DataLoss      []byte
	LeaseWaitMs   int
	StartedAt     time.Time
	Events        []MapEvent
}

// MapEvent is a line of the journal that becomes an event of the report.
type MapEvent struct {
	At     time.Time
	Step   string
	Kind   string
	Detail map[string]any
}

// StepNames lists the names of the steps of a task for the input, in order.
func (r *Runner) StepNames(in Input) ([]string, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	steps, err := r.steps(raw)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = s.Name
	}
	return out, nil
}

// RecordMapGroupRun inserts the task and its run rows in one transaction on conn, a connection to the system database of the
// new map primary. The task is pending: the engine claims it once its gate is open and runs F8 to F13 for group 0 and every
// step for the ordinary groups of the old server.
func (r *Runner) RecordMapGroupRun(ctx context.Context, conn *pgx.Conn, rec MapRecord) (int64, error) {
	var existing int64
	err := conn.QueryRow(ctx, `SELECT task_id FROM kingres_cp.failover_run WHERE options->>'journalId' = $1`, rec.JournalID).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	names, err := r.StepNames(rec.Input)
	if err != nil {
		return 0, err
	}
	done := map[string]bool{StepCheck: true}
	for _, s := range []string{StepFreeze, StepStop, StepLease, StepChoose, StepHandOver, StepPromote, StepCatalog} {
		done[StepName(0, s)] = true
	}
	states := make([]task.StepState, len(names))
	for i, n := range names {
		st := task.StepPending
		if done[n] {
			st = task.StepDone
		}
		states[i] = task.StepState{Name: n, State: st}
	}
	raw, _ := json.Marshal(rec.Input)
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	now := time.Now()
	t, err := task.NewPGStore(tx).Create(ctx, task.Task{Kind: KindFailover, SubjectType: SubjectType, SubjectID: rec.Input.ServerID, Input: raw,
		Steps: states, CreatedAt: now, UpdatedAt: now, CreatedBy: orStr(rec.Input.RequestedBy, "system")})
	if err != nil {
		return 0, err
	}
	opts := map[string]any{}
	_ = json.Unmarshal(raw, &opts)
	opts["journalId"] = rec.JournalID
	ob, _ := json.Marshal(opts)
	if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.failover_run (task_id, kind, trigger, mode, server_id, requested_by, options, expected_term, started_at)
		VALUES ($1, 'failover', $2, $3, $4, $5, $6, $7, $8)`,
		t.ID, orStr(rec.Input.Trigger, "manual"), rec.Input.Mode, rec.Input.ServerID, rec.Input.RequestedBy, ob, rec.TermBefore, startOr(rec.StartedAt, now)); err != nil {
		return 0, err
	}
	for i, g := range rec.Input.Groups {
		if g != 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.failover_group (task_id, group_id, seq, old_server, term_before) VALUES ($1, $2, $3, $4, $5)`,
				t.ID, g, i, rec.Input.ServerID, rec.TermBefore); err != nil {
				return 0, err
			}
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.failover_group (task_id, group_id, seq, state, old_server, old_node_id, new_server, new_node_id,
				chosen_standby_id, decision, data_loss, term_before, term_after, timeline, lease_wait_ms, started_at, promoted_at)
			VALUES ($1, 0, $2, 'promoted', $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, now())`,
			t.ID, i, rec.Input.ServerID, rec.OldNode, rec.NewServer, rec.NewNode, rec.ChosenStandby, nullJSON(rec.Decision), nullJSON(rec.DataLoss),
			rec.TermBefore, rec.TermAfter, rec.Timeline, rec.LeaseWaitMs, startOr(rec.StartedAt, now)); err != nil {
			return 0, err
		}
	}
	for i, e := range rec.Events {
		b, _ := json.Marshal(e.Detail)
		zero := int32(0)
		if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.failover_event (task_id, seq, at, group_id, step, kind, detail) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			t.ID, i+1, startOr(e.At, now), zero, e.Step, e.Kind, b); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(ctx, CountAutomaticSQL, t.ID); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return t.ID, nil
}

func startOr(t, d time.Time) time.Time {
	if t.IsZero() {
		return d
	}
	return t
}

func nullJSON(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

// MapAttempt is a bootstrap of the map group that was given up before the promotion (issue 86): the standby's server had no writable system database, so the
// report is written later, by the leader, from what the journal holds. It records an outcome of "cancelled" with the group 0 failed, and the events of the journal.
type MapAttempt struct {
	JournalID     string
	OldServer     string
	Trigger       string
	RequestedBy   string
	AllowDataLoss bool
	TermBefore    int64
	StartedAt     time.Time
	// AbandonedAt and Reason are when and why it was given up.
	AbandonedAt time.Time
	Reason      string
	// Candidate is the server that ran the bootstrap.
	Candidate string
	// PinServer is the standby that was chosen (empty when none was).
	PinServer string
	// Verdict and Message are the verdict of the data-loss rule that the bootstrap read last (empty when it never judged).
	Verdict, Message string
	Events           []MapEvent
}

// RecordMapAttempt inserts the report of a given-up bootstrap in one transaction on conn (the system database of the leader). A second call for the same
// journal changes nothing and returns the same id, and so does a journal that was recorded as a promotion (RecordMapGroupRun).
func (r *Runner) RecordMapAttempt(ctx context.Context, conn *pgx.Conn, a MapAttempt) (int64, error) {
	// One transaction holds an advisory lock on the journal id from the look to the insert: a retry after a timeout and the leader's own delivery run at the same
	// time, and without the lock both would look, find nothing and insert (two reports of one bootstrap).
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "kingres.mapattempt:"+a.JournalID); err != nil {
		return 0, err
	}
	var existing int64
	err = tx.QueryRow(ctx, `SELECT task_id FROM kingres_cp.failover_run WHERE options->>'journalId' = $1`, a.JournalID).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	in := Input{Mode: ModeHard, ServerID: a.OldServer, Groups: []int32{0}, Trigger: orStr(a.Trigger, "manual"), RequestedBy: a.RequestedBy, AllowDataLoss: a.AllowDataLoss,
		Comment: "the map group (bootstrap " + a.JournalID + ", given up)"}
	names, err := r.StepNames(in)
	if err != nil {
		return 0, err
	}
	states := make([]task.StepState, len(names))
	for i, n := range names {
		states[i] = task.StepState{Name: n, State: task.StepPending}
	}
	raw, _ := json.Marshal(in)
	opts := map[string]any{}
	_ = json.Unmarshal(raw, &opts)
	opts["journalId"] = a.JournalID
	ob, _ := json.Marshal(opts)
	prog, _ := json.Marshal(map[string]any{"steps": states, "detail": "given up: " + a.Reason})
	now := time.Now()
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, progress, created_at, updated_at, created_by)
		VALUES ($1, 'failed', $2, $3, $4, $5, $6, $7, $8) RETURNING id`, KindFailover, SubjectType, a.OldServer, raw, prog, startOr(a.StartedAt, now), now, orStr(a.RequestedBy, "system")).Scan(&id); err != nil {
		return 0, err
	}
	end := startOr(a.AbandonedAt, now)
	if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.failover_run (task_id, kind, trigger, mode, server_id, requested_by, options, expected_term, started_at, finished_at, outcome, error)
		VALUES ($1, 'failover', $2, $3, $4, $5, $6, $7, $8, $9, 'cancelled', $10)`,
		id, in.Trigger, in.Mode, a.OldServer, a.RequestedBy, ob, a.TermBefore, startOr(a.StartedAt, now), end, truncate("the bootstrap of the map group was given up: "+a.Reason, 500)); err != nil {
		return 0, err
	}
	dl := DataLoss{Verdict: orStr(a.Verdict, VerdictUnknown), Message: a.Message, AsyncDatabases: []string{}, UnreadableServerIDs: []string{}}
	dlb, _ := json.Marshal(dl)
	if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.failover_group (task_id, group_id, seq, state, old_server, new_server, data_loss, term_before, started_at, finished_at, error)
		VALUES ($1, 0, 0, 'failed', $2, nullif($3, ''), $4, $5, $6, $7, $8)`,
		id, a.OldServer, a.PinServer, dlb, a.TermBefore, startOr(a.StartedAt, now), end, truncate("given up by "+orStr(a.Candidate, "a standby's server")+": "+a.Reason, 500)); err != nil {
		return 0, err
	}
	for i, e := range a.Events {
		b, _ := json.Marshal(e.Detail)
		if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.failover_event (task_id, seq, at, group_id, step, kind, detail) VALUES ($1, $2, $3, 0, $4, $5, $6)`,
			id, i+1, startOr(e.At, now), e.Step, e.Kind, b); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return id, nil
}
