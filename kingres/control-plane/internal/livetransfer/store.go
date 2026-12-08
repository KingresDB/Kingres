// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Records reads and writes the tables of migration 0059 in the system database. Run opens a transaction on the system database of the
// cluster (the same shape as transfer.Records), so a caller decides how the connection is made.
type Records struct {
	Run func(ctx context.Context, f func(tx pgx.Tx) error) error
}

// The states of the column live_transfer.state.
const (
	StateDraft         = "draft"
	StatePreflight     = "preflight"
	StateReady         = "ready"
	StatePreparing     = "preparing"
	StateCopying       = "copying"
	StateStreaming     = "streaming"
	StateWaitingTarget = "waiting_target"
	StateCutover       = "cutover"
	StateFinishing     = "finishing"
	StateFinished      = "finished"
	StatePaused        = "paused"
	StateBroken        = "broken"
	StateExpired       = "expired"
	StateAbandoning    = "abandoning"
	StateAbandoned     = "abandoned"
	StateFailed        = "failed"
)

// EndStates are the states of a transfer that is over: no slot, no role and no rule belongs to it any more, and the unique index of one
// transfer per database does not count it. Every other state is active.
var EndStates = []string{StateFinished, StateAbandoned, StateFailed, StateExpired}

// ActiveCount is the number of transfers in an active state (the numerator of liveTransfer.maxActive, and what refuses to switch the
// feature off: rule R1).
func (r Records) ActiveCount(ctx context.Context) (int, error) {
	var n int
	err := r.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.live_transfer WHERE state <> ALL ($1)`, EndStates).Scan(&n)
	})
	return n, err
}
