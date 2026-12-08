// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// A step that cannot use its secret pauses the transfer with the state detail credential_missing or binding_mismatch (design section 27.7) and the pass of the keeper
// takes it back to the state it was in when the secret opens again (the key is back, or the administrator entered the login again). Only the states in which the
// transfer is still being made or is streaming are paused: an abandon, a finish and a cutover keep their own state and their own way of waiting.

// pausable are the states from which a missing secret pauses a transfer.
var pausable = []string{StatePreparing, StateCopying, StateStreaming, StateWaitingTarget}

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

// Resume implements CredentialPauses.
func (r RecordsCredentialPauses) Resume(ctx context.Context, id int64) (bool, error) {
	var done bool
	err := r.Records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state = progress ->> 'pausedFrom', state_detail = NULL, progress = progress - 'pausedFrom', updated_at = now()
			WHERE transfer_id = $1 AND state = 'paused' AND state_detail IN ('credential_missing', 'binding_mismatch') AND progress ->> 'pausedFrom' = ANY ($2)`, id, pausable)
		done = err == nil && tag.RowsAffected() == 1
		return err
	})
	return done, err
}

// ResumeOpened takes back the transfers that a secret paused and whose secrets open now (open returns nil). A transfer whose secrets still do not open stays paused;
// the ids that were resumed are returned.
func ResumeOpened(ctx context.Context, p CredentialPauses, open func(ctx context.Context, transferID int64) error) ([]int64, error) {
	ids, err := p.Paused(ctx)
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, id := range ids {
		if open(ctx, id) != nil {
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
