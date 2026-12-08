// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// A step that cannot use its secret pauses the transfer with the state detail credential_missing or binding_mismatch (design section 27.7) and the pass of the keeper
// takes it back to the state it was in when the secret opens again (the key is back, or the administrator entered the login again). Only the states in which the
// transfer is still being made or is streaming are paused: an abandon, a finish and a cutover keep their own state and their own way of waiting.
//
// A transfer that is ready or preparing is driven by the task transfer.out.prepare, and that task failed when its step could not open the secret (the pause happens
// in Open, before the step has done any work). The resume therefore leaves a mark in the progress (redrive), and the keeper submits the task again (RedrivePrepare,
// ADR 0077): the steps of the prepare are record-driven, so the new run skips what exists and goes on from the step that paused. A copying, streaming or
// waiting_target transfer has no task; the keeper drives it (the observer of the copy, the rotation).

// pausable are the states from which a missing secret pauses a transfer.
var pausable = []string{StateReady, StatePreparing, StateCopying, StateStreaming, StateWaitingTarget}

// redriven are the states whose resume needs the prepare task to be submitted again: the task that paused the transfer failed with its step.
var redriven = []string{StateReady, StatePreparing}

// CredentialPauses is the record of the pauses that a secret causes.
type CredentialPauses interface {
	// Pause moves the transfer to paused with the detail and remembers the state it left; it does nothing for a transfer that is in another state.
	Pause(ctx context.Context, transferID int64, detail string) (bool, error)
	// Paused lists the transfers that a secret paused.
	Paused(ctx context.Context) ([]int64, error)
	// Resume moves a transfer that a secret paused back to the state it left.
	Resume(ctx context.Context, transferID int64) (bool, error)
}

// RecordsCredentialPauses is CredentialPauses over the system database.
type RecordsCredentialPauses struct{ Records Records }

var _ CredentialPauses = RecordsCredentialPauses{}

// Pause implements CredentialPauses.
func (r RecordsCredentialPauses) Pause(ctx context.Context, id int64, detail string) (bool, error) {
	var done bool
	err := r.Records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET
				progress = jsonb_set(coalesce(progress, '{}'::jsonb), '{pausedFrom}', to_jsonb(state)), state = 'paused', state_detail = $2, updated_at = now()
			WHERE transfer_id = $1 AND state = ANY ($3)`, id, detail, pausable)
		done = err == nil && tag.RowsAffected() == 1
		return err
	})
	return done, err
}

// Paused implements CredentialPauses.
func (r RecordsCredentialPauses) Paused(ctx context.Context) ([]int64, error) {
	var out []int64
	err := r.Records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT transfer_id FROM kingres_cp.live_transfer WHERE state = 'paused' AND state_detail IN ('credential_missing', 'binding_mismatch') AND progress ? 'pausedFrom' ORDER BY transfer_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

// Resume implements CredentialPauses. A transfer that goes back to ready or preparing also gets the mark that makes the keeper submit its prepare task again.
func (r RecordsCredentialPauses) Resume(ctx context.Context, id int64) (bool, error) {
	var done bool
	err := r.Records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state = progress ->> 'pausedFrom', state_detail = NULL, updated_at = now(),
				progress = CASE WHEN progress ->> 'pausedFrom' = ANY ($3) THEN jsonb_set(progress - 'pausedFrom', '{redrive}', 'true'::jsonb) ELSE progress - 'pausedFrom' END
			WHERE transfer_id = $1 AND state = 'paused' AND state_detail IN ('credential_missing', 'binding_mismatch') AND progress ->> 'pausedFrom' = ANY ($2)`, id, pausable, redriven)
		done = err == nil && tag.RowsAffected() == 1
		return err
	})
	return done, err
}

// ResumeOpened takes back the transfers that a secret paused and whose secrets open now (open returns nil). A transfer whose secrets still do not open stays paused;
// the ids that were resumed are returned. notOpen, when given, is told of every transfer that stays paused and why, so that the caller can show it once.
func ResumeOpened(ctx context.Context, p CredentialPauses, open func(ctx context.Context, transferID int64) error, notOpen ...func(transferID int64, err error)) ([]int64, error) {
	ids, err := p.Paused(ctx)
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, id := range ids {
		if err := open(ctx, id); err != nil {
			for _, f := range notOpen {
				f(id, err)
			}
			continue
		}
		if ok, err := p.Resume(ctx, id); err != nil {
			return out, err
		} else if ok {
			out = append(out, id)
		}
	}
	return out, nil
}

// Redrives is the record of the transfers whose prepare task has to be submitted again after a resume.
type Redrives interface {
	// Pending lists the transfers that are ready or preparing and carry the mark of a resume.
	Pending(ctx context.Context) ([]int64, error)
	// Driven removes the mark of a transfer whose task was submitted.
	Driven(ctx context.Context, transferID int64) error
}

var _ Redrives = RecordsCredentialPauses{}

// Pending implements Redrives.
func (r RecordsCredentialPauses) Pending(ctx context.Context) ([]int64, error) {
	var out []int64
	err := r.Records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT transfer_id FROM kingres_cp.live_transfer WHERE direction = 'out' AND state = ANY ($1) AND progress @> '{"redrive": true}' ORDER BY transfer_id`, redriven)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

// Driven implements Redrives.
func (r RecordsCredentialPauses) Driven(ctx context.Context, id int64) error {
	return r.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = progress - 'redrive' WHERE transfer_id = $1`, id)
		return err
	})
}

// RedrivePrepare submits the prepare task again for every transfer that a resume put back to ready or preparing. The mark is removed once the task is submitted; a task of
// the transfer that still runs (submit answers ErrBusy: the task that paused it is still ending, or another pass was first) leaves the mark for the next pass, so that a
// task is never submitted twice. The ids that got a task are returned; the first error that is not a busy answer is returned after the others were tried.
func RedrivePrepare(ctx context.Context, r Redrives, submit func(ctx context.Context, transferID int64) error) ([]int64, error) {
	ids, err := r.Pending(ctx)
	if err != nil {
		return nil, err
	}
	var out []int64
	var first error
	for _, id := range ids {
		if err := submit(ctx, id); err != nil {
			if !errors.Is(err, ErrBusy) && first == nil {
				first = err
			}
			continue
		}
		out = append(out, id)
		if err := r.Driven(ctx, id); err != nil && first == nil {
			first = err
		}
	}
	return out, first
}
