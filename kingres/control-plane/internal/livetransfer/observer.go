// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// The observer that moves a push from copying to streaming (design sections 12 and 27.14): the transfer is copying until every table of every subscription is
// ready on the target, and only then streaming. The position of a slot is never the proof (R6).

// StateMover moves the state of a transfer only when it is still in the state it was read in, so that a pause, a break or an abandon that happened meanwhile is
// never overwritten. It says whether it moved.
type StateMover interface {
	Move(ctx context.Context, transferID int64, from, to string) (bool, error)
}

// RecordsStateMove is StateMover over the system database.
type RecordsStateMove struct{ Records Records }

var _ StateMover = RecordsStateMove{}

// Move implements StateMover.
func (r RecordsStateMove) Move(ctx context.Context, id int64, from, to string) (bool, error) {
	var moved bool
	err := r.Records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state = $3, state_detail = NULL, updated_at = now() WHERE transfer_id = $1 AND state = $2`, id, from, to)
		moved = err == nil && tag.RowsAffected() == 1
		return err
	})
	return moved, err
}

// StreamFinishedCopies looks at every transfer that is copying: when the copy is over (OutRun.CopyFinished) it moves the transfer to streaming. A transfer whose
// secrets do not open or whose target does not answer is left for the next pass; the first error is returned with the ids that moved.
func StreamFinishedCopies(ctx context.Context, rows []TransferRow, mv StateMover, f RunFactory) ([]int64, error) {
	var done []int64
	var first error
	for _, t := range rows {
		if t.State != StateCopying {
			continue
		}
		run, err := f.Open(ctx, t.ID)
		if err != nil {
			first = firstErr(first, err)
			continue
		}
		ok, err := run.CopyFinished(ctx)
		if err == nil && ok {
			var moved bool
			if moved, err = mv.Move(ctx, t.ID, StateCopying, StateStreaming); err == nil && moved {
				done = append(done, t.ID)
			}
		}
		if c, ok := run.Target.(interface{ Close(context.Context) }); ok {
			c.Close(ctx)
		}
		first = firstErr(first, err)
	}
	return done, first
}
