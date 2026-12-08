// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// The WAL allowance of the live transfer (design rule R8, phase 20 section 17): every logical slot that a transfer holds on an instance may retain up
// to liveTransfer.maxRetainedWalBytes before the keeper drops it, so the WAL device of the server that holds the instance must have room for that term.
// The term is counted where the slots are: the main slot and the permanent tablesync slots of every active transfer, read from the records that the
// transfer wrote before it made them (rule R13). This phase needs no exclusion with wal.move: the term only enters the size check of the move (and of
// the setup, the Configuration push and the disk alert, which use the same function).

// SlotsPerNode counts the slots of active transfers on the source side, per instance (node id). A slot that is recorded and not yet made is counted:
// the record is written first, so the count is never lower than what the instance holds.
func (r Records) SlotsPerNode(ctx context.Context) (map[int]int, error) {
	out := map[int]int{}
	err := r.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT o.node_id, count(*) FROM kingres_cp.live_transfer_object o
			JOIN kingres_cp.live_transfer t ON t.transfer_id = o.transfer_id
			WHERE o.side = 'source' AND o.kind = 'slot' AND o.node_id IS NOT NULL AND o.state <> 'dropped' AND t.state <> ALL ($1)
			GROUP BY o.node_id`, EndStates)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var node, n int
			if err := rows.Scan(&node, &n); err != nil {
				return err
			}
			out[node] = n
		}
		return rows.Err()
	})
	return out, err
}

// WALAllowance is the term of the live transfer for walcheck.NeedBytes: nodes gives the instance (node id) at each position of the caller's list, slots
// the slots per instance, and the term of an instance is slots times maxRetainedWalBytes. A position outside the list, or an instance with no slot,
// has no term.
func WALAllowance(maxRetainedWalBytes int64, nodes []int, slots map[int]int) walcheck.AllowanceFunc {
	return func(i int) int64 {
		if i < 0 || i >= len(nodes) || maxRetainedWalBytes <= 0 {
			return 0
		}
		return int64(slots[nodes[i]]) * maxRetainedWalBytes
	}
}
