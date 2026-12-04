// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// DB is the subset of pgx that PGStore needs; *pgxpool.Pool and *pgx.Conn
// satisfy it.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// PGStore keeps tasks in kingres_cp.task of the system database.
type PGStore struct{ db DB }

// NewPGStore returns a store on db, a connection to kingres_system.
func NewPGStore(db DB) *PGStore { return &PGStore{db: db} }

const cols = `id, kind, state, subject_type, subject_id, input, progress, error, cancel_requested,
	created_at, updated_at, created_by, coalesce(lease_holder, ''), coalesce(lease_expires_at, 'epoch'), lease_epoch`

type progressJSON struct {
	Detail  string      `json:"detail,omitempty"`
	Mark    string      `json:"mark,omitempty"`
	Percent float64     `json:"percent"`
	Steps   []StepState `json:"steps"`
}

func scan(row pgx.Row) (Task, error) {
	var t Task
	var state string
	var prog, errj []byte
	err := row.Scan(&t.ID, &t.Kind, &state, &t.SubjectType, &t.SubjectID, &t.Input, &prog, &errj,
		&t.CancelRequested, &t.CreatedAt, &t.UpdatedAt, &t.CreatedBy, &t.Holder, &t.LeaseExpires, &t.Epoch)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Task{}, ErrNotFound
		}
		return Task{}, err
	}
	t.State = State(state)
	var p progressJSON
	if err := json.Unmarshal(prog, &p); err != nil {
		return Task{}, fmt.Errorf("task %d: progress: %w", t.ID, err)
	}
	t.Percent, t.Steps, t.Detail, t.Mark = p.Percent, p.Steps, p.Detail, p.Mark
	if len(errj) > 0 {
		var e Error
		if err := json.Unmarshal(errj, &e); err == nil {
			t.Error = &e
		}
	}
	return t, nil
}

// Create implements Store.
func (s *PGStore) Create(ctx context.Context, t Task) (Task, error) {
	prog, _ := json.Marshal(progressJSON{Steps: t.Steps})
	row := s.db.QueryRow(ctx, `INSERT INTO kingres_cp.task
		(kind, state, subject_type, subject_id, input, progress, created_at, updated_at, created_by)
		VALUES ($1, 'pending', $2, $3, $4, $5, $6, $6, $7) RETURNING `+cols,
		t.Kind, t.SubjectType, t.SubjectID, []byte(t.Input), prog, t.CreatedAt, t.CreatedBy)
	out, err := scan(row)
	var pe *pgconn.PgError
	if x := excluded(t.Kind, err); x != nil {
		return Task{}, x
	}
	if errors.As(err, &pe) && pe.Code == "23505" {
		return Task{}, ErrSubjectBusy
	}
	return out, err
}

// ActiveFor implements ActiveStore.
func (s *PGStore) ActiveFor(ctx context.Context, kind, subjType, subjID string) (bool, error) {
	var yes bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.task WHERE kind = $1 AND subject_type = $2 AND subject_id = $3
		AND state IN ('pending', 'running', 'paused'))`, kind, subjType, subjID).Scan(&yes)
	return yes, err
}

// Get implements Store.
func (s *PGStore) Get(ctx context.Context, id int64) (Task, error) {
	return scan(s.db.QueryRow(ctx, `SELECT `+cols+` FROM kingres_cp.task WHERE id = $1`, id))
}

// The lease is written and compared with clock_timestamp() of the database:
// every server asks the same clock, so servers whose own clocks differ agree on
// whether a lease has expired. $2 is the lease length in seconds.
//
// A task whose guard is held (see GuardKey) is not claimed: the claim tries the exclusive advisory lock of the task
// and skips the row when a guard holds it shared, as it skips a row that another claim has locked.
const claimSQL = `UPDATE kingres_cp.task SET state = 'running', lease_holder = $1,
	lease_expires_at = clock_timestamp() + make_interval(secs => $2::float8), lease_epoch = lease_epoch + 1, updated_at = clock_timestamp()
	WHERE id = (SELECT id FROM kingres_cp.task
	            WHERE %s AND (state = 'pending' OR (state = 'running' AND lease_expires_at <= clock_timestamp()))
	              AND pg_try_advisory_xact_lock(` + guardKeyBase + ` + id)
	            ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED)
	RETURNING ` + cols

// guardKeyBase is the start of the advisory lock keys of the guards of tasks.
const guardKeyBase = "5278100627742580736::bigint"

// GuardKey is the key of the advisory lock that a guard of the task holds (shared) while it must not be claimed
// by another server: a call that starts work is on its way, and a new holder that settled the task's records
// meanwhile would not know about it (internal/rebalance, guard.go). An advisory lock and not a lock on the row
// of the task: a lock on the row keeps a schema change of the table and a delete of the row waiting too.
func GuardKey(taskID int64) int64 { return 5278100627742580736 + taskID }

// Claim implements Store.
func (s *PGStore) Claim(ctx context.Context, holder string, lease time.Duration) (*Task, error) {
	t, err := scan(s.db.QueryRow(ctx, fmt.Sprintf(claimSQL, "true"), holder, lease.Seconds()))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return &t, err
}

// kindCond is the condition of claimSQL for a kind filter; the kinds are the parameter $3.
func kindCond(f KindFilter) string {
	if f.Exclude {
		return "NOT (kind = ANY($3::text[]))"
	}
	return "kind = ANY($3::text[])"
}

// ClaimKinds implements KindClaimStore: Claim for the tasks that the filter lets through.
func (s *PGStore) ClaimKinds(ctx context.Context, holder string, lease time.Duration, f KindFilter) (*Task, error) {
	if len(f.Kinds) == 0 {
		return s.Claim(ctx, holder, lease)
	}
	t, err := scan(s.db.QueryRow(ctx, fmt.Sprintf(claimSQL, kindCond(f)), holder, lease.Seconds(), f.Kinds))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return &t, err
}

// ClaimID implements Store.
func (s *PGStore) ClaimID(ctx context.Context, id int64, holder string, lease time.Duration) (*Task, error) {
	t, err := scan(s.db.QueryRow(ctx, fmt.Sprintf(claimSQL, "id = $3"), holder, lease.Seconds(), id))
	if errors.Is(err, ErrNotFound) {
		if _, gerr := s.Get(ctx, id); gerr != nil {
			return nil, gerr
		}
		return nil, nil
	}
	return &t, err
}

func (s *PGStore) heldOrErr(ctx context.Context, tag pgconn.CommandTag, id int64) error {
	if tag.RowsAffected() == 1 {
		return nil
	}
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	return ErrLeaseLost
}

// Renew implements Store.
func (s *PGStore) Renew(ctx context.Context, id int64, l Lease, lease time.Duration) error {
	tag, err := s.db.Exec(ctx, `UPDATE kingres_cp.task SET lease_expires_at = clock_timestamp() + make_interval(secs => $4::float8)
		WHERE id = $1 AND lease_holder = $2 AND lease_epoch = $3 AND state = 'running'`, id, l.Holder, l.Epoch, lease.Seconds())
	if err != nil {
		return err
	}
	return s.heldOrErr(ctx, tag, id)
}

// SetStep implements Store.
//
// The holder and the epoch are checked in the very statement that records the step, and a step is
// marked running only while the lease has not expired by the database's clock: the check and the
// record are atomic, and the row lock orders them against a claim of another server.
func (s *PGStore) SetStep(ctx context.Context, id int64, l Lease, i int, state string, pct float64) (bool, error) {
	var cancel bool
	err := s.db.QueryRow(ctx, `UPDATE kingres_cp.task SET
		progress = jsonb_set(jsonb_set(progress, ARRAY['steps', $4::text, 'state'], to_jsonb($5::text)), '{percent}', to_jsonb($6::float8)),
		updated_at = clock_timestamp()
		WHERE id = $1 AND lease_holder = $2 AND lease_epoch = $3 AND state = 'running'
		  AND ($5::text <> 'running' OR lease_expires_at > clock_timestamp()) RETURNING cancel_requested`,
		id, l.Holder, l.Epoch, strconv.Itoa(i), state, pct).Scan(&cancel)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, gerr := s.Get(ctx, id); gerr != nil {
			return false, gerr
		}
		return false, ErrLeaseLost
	}
	return cancel, err
}

// Finish implements Store.
func (s *PGStore) Finish(ctx context.Context, id int64, l Lease, state State, e *Error) error {
	var ej []byte
	if e != nil {
		ej, _ = json.Marshal(e)
	}
	tag, err := s.db.Exec(ctx, `UPDATE kingres_cp.task SET state = $4, error = $5, updated_at = clock_timestamp(),
		progress = CASE WHEN $4 = 'done' THEN jsonb_set(progress, '{percent}', '100') ELSE progress END,
		lease_holder = NULL, lease_expires_at = NULL
		WHERE id = $1 AND lease_holder = $2 AND lease_epoch = $3 AND state = 'running'`, id, l.Holder, l.Epoch, string(state), ej)
	if err != nil {
		return err
	}
	return s.heldOrErr(ctx, tag, id)
}

// RequestCancel implements Store.
func (s *PGStore) RequestCancel(ctx context.Context, id int64, now time.Time) error {
	t, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	switch t.State {
	case Done, Failed:
		return ErrNotCancellable
	case Pending, Paused:
		ej, _ := json.Marshal(Error{Code: CodeCanceled, Message: "The task was canceled before it started."})
		tag, err := s.db.Exec(ctx, `UPDATE kingres_cp.task SET state = 'failed', error = $2, updated_at = $3
			WHERE id = $1 AND state IN ('pending', 'paused')`, id, ej, now)
		if err == nil && tag.RowsAffected() == 0 {
			// It started meanwhile: ask it to stop instead.
			_, err = s.db.Exec(ctx, `UPDATE kingres_cp.task SET cancel_requested = true WHERE id = $1`, id)
		}
		return err
	default:
		_, err := s.db.Exec(ctx, `UPDATE kingres_cp.task SET cancel_requested = true WHERE id = $1`, id)
		return err
	}
}

// RequestCancelIf implements CondCancelStore: every write names the state that the caller decided on, so a task that changed state in between is not ended or
// marked on the strength of an old read.
func (s *PGStore) RequestCancelIf(ctx context.Context, id int64, now time.Time, seen State, fail *Error) error {
	var tag pgconn.CommandTag
	var err error
	switch seen {
	case Done, Failed:
		return ErrNotCancellable
	case Pending, Paused:
		ej, merr := json.Marshal(fail)
		if merr != nil {
			return merr
		}
		tag, err = s.db.Exec(ctx, `UPDATE kingres_cp.task SET state = 'failed', error = $2, updated_at = $3 WHERE id = $1 AND state = $4`, id, ej, now, string(seen))
	default:
		tag, err = s.db.Exec(ctx, `UPDATE kingres_cp.task SET cancel_requested = true WHERE id = $1 AND state = $2`, id, string(seen))
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	t, gerr := s.Get(ctx, id)
	if gerr != nil {
		return gerr
	}
	if t.State == Done || t.State == Failed {
		return ErrNotCancellable
	}
	return ErrStateChanged
}

// List implements Store.
func (s *PGStore) List(ctx context.Context, limit int) ([]Task, error) {
	rows, err := s.db.Query(ctx, `SELECT `+cols+` FROM kingres_cp.task ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Pause implements PauseStore.
func (s *PGStore) Pause(ctx context.Context, id int64, l Lease, reason string) error {
	tag, err := s.db.Exec(ctx, `UPDATE kingres_cp.task SET state = 'paused', updated_at = clock_timestamp(),
		progress = jsonb_set(progress, '{detail}', to_jsonb($4::text)), lease_holder = NULL, lease_expires_at = NULL
		WHERE id = $1 AND lease_holder = $2 AND lease_epoch = $3 AND state = 'running'`, id, l.Holder, l.Epoch, reason)
	if err != nil {
		return err
	}
	return s.heldOrErr(ctx, tag, id)
}

// Resume implements PauseStore.
func (s *PGStore) Resume(ctx context.Context, id int64) error {
	tag, err := s.db.Exec(ctx, `UPDATE kingres_cp.task SET state = 'pending', cancel_requested = false, updated_at = clock_timestamp()
		WHERE id = $1 AND state = 'paused'`, id)
	if err != nil {
		// the task that is resumed is named by its own kind, so that a refusal (the exclusion of migration 0045 for an import, 0009 and 0041 for the others) says what is refused
		kind := "rebalance"
		if t, gerr := s.Get(ctx, id); gerr == nil {
			kind = t.Kind
		}
		if x := excluded(kind, err); x != nil {
			return x
		}
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	return ErrNotPaused
}

// SetMark implements MarkStore: the update is conditional on the lease, the epoch and on no cancel request (one statement, so a cancel and a mark cannot both win),
// and its row count is checked, so a mark that returns without error is in the table.
func (s *PGStore) SetMark(ctx context.Context, id int64, l Lease, mark string) error {
	tag, err := s.db.Exec(ctx, `UPDATE kingres_cp.task SET progress = jsonb_set(progress, '{mark}', to_jsonb($4::text))
		WHERE id = $1 AND lease_holder = $2 AND lease_epoch = $3 AND state = 'running' AND NOT cancel_requested`, id, l.Holder, l.Epoch, mark)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	// Nothing was written: the lease is gone, or a cancel is recorded (the lease is checked first).
	t, gerr := s.Get(ctx, id)
	if gerr != nil {
		return gerr
	}
	if t.Holder == l.Holder && t.Epoch == l.Epoch && t.State == Running && t.CancelRequested {
		return ErrCancelRequested
	}
	return ErrLeaseLost
}

// SetDetail implements DetailStore.
func (s *PGStore) SetDetail(ctx context.Context, id int64, l Lease, detail string) error {
	tag, err := s.db.Exec(ctx, `UPDATE kingres_cp.task SET progress = jsonb_set(progress, '{detail}', to_jsonb($4::text))
		WHERE id = $1 AND lease_holder = $2 AND lease_epoch = $3 AND state = 'running'`, id, l.Holder, l.Epoch, detail)
	if err != nil {
		return err
	}
	return s.heldOrErr(ctx, tag, id)
}

// ResumeIf implements CondResumeStore: the update matches the pause that the caller saw (its time and its detail), in one statement.
func (s *PGStore) ResumeIf(ctx context.Context, id int64, pausedAt time.Time, detail string) error {
	tag, err := s.db.Exec(ctx, `UPDATE kingres_cp.task SET state = 'pending', cancel_requested = false, updated_at = clock_timestamp()
		WHERE id = $1 AND state = 'paused' AND updated_at = $2 AND coalesce(progress->>'detail', '') = $3`, id, pausedAt, detail)
	if err != nil {
		kind := "rebalance"
		if t, gerr := s.Get(ctx, id); gerr == nil {
			kind = t.Kind
		}
		if x := excluded(kind, err); x != nil {
			return x
		}
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	return ErrNotPaused
}

// SetPausedDetailIf implements CondResumeStore. It leaves updated_at as it is, so that the pause keeps its time.
func (s *PGStore) SetPausedDetailIf(ctx context.Context, id int64, pausedAt time.Time, detail, newDetail string) error {
	tag, err := s.db.Exec(ctx, `UPDATE kingres_cp.task SET progress = jsonb_set(progress, '{detail}', to_jsonb($4::text))
		WHERE id = $1 AND state = 'paused' AND updated_at = $2 AND coalesce(progress->>'detail', '') = $3`, id, pausedAt, detail, newDetail)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	return ErrNotPaused
}
