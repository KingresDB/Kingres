// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// RecordsJournal is the Journal of one transfer over the tables of migration 0053 (rule R13: an object is written as planned before it is made).
type RecordsJournal struct {
	Records    Records
	TransferID int64
	// NodeOf gives the instance (node id) of the primary of a group, written with a slot so that the WAL allowance of the device counts the slot where
	// it is; nil, or false, writes none.
	NodeOf func(ctx context.Context, group int) (int, bool)
}

var _ Journal = RecordsJournal{}

func groupArg(g int) any {
	if g < 0 {
		return nil
	}
	return g
}

// Objects implements Journal.
func (j RecordsJournal) Objects(ctx context.Context) ([]Object, error) {
	var out []Object
	err := j.Records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT side, kind, name, group_id, remote_oid, state FROM kingres_cp.live_transfer_object WHERE transfer_id = $1 ORDER BY object_id`, j.TransferID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			o := Object{Group: -1}
			var group *int
			var oid *int64
			if err := rows.Scan(&o.Side, &o.Kind, &o.Name, &group, &oid, &o.State); err != nil {
				return err
			}
			if group != nil {
				o.Group = *group
			}
			if oid != nil {
				o.OID = uint32(*oid)
			}
			out = append(out, o)
		}
		return rows.Err()
	})
	return out, err
}

// Plan implements Journal: the object is recorded as planned, and an object that is already recorded is left as it is.
func (j RecordsJournal) Plan(ctx context.Context, o Object) error {
	var node any
	if o.Kind == KindSlot && o.Side == SideSource && j.NodeOf != nil {
		if n, ok := j.NodeOf(ctx, o.Group); ok {
			node = n
		}
	}
	return j.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.live_transfer_object (transfer_id, side, kind, name, group_id, node_id, state)
			VALUES ($1, $2, $3, $4, $5, $6, 'planned') ON CONFLICT DO NOTHING`, j.TransferID, o.Side, o.Kind, o.Name, groupArg(o.Group), node)
		return err
	})
}

// Mark implements Journal.
func (j RecordsJournal) Mark(ctx context.Context, o Object, state string) error {
	return j.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer_object SET state = $6, updated_at = now()
			WHERE transfer_id = $1 AND side = $2 AND kind = $3 AND name = $4 AND COALESCE(group_id, -1) = $5`, j.TransferID, o.Side, o.Kind, o.Name, o.Group, state)
		return err
	})
}

// SetOID implements Journal.
func (j RecordsJournal) SetOID(ctx context.Context, o Object, oid uint32) error {
	return j.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer_object SET remote_oid = $6, updated_at = now()
			WHERE transfer_id = $1 AND side = $2 AND kind = $3 AND name = $4 AND COALESCE(group_id, -1) = $5`, j.TransferID, o.Side, o.Kind, o.Name, o.Group, int64(oid))
		return err
	})
}

// Transition implements Journal: the state of the transfer and the code or sentence that goes with it (never a text of another server).
func (j RecordsJournal) Transition(ctx context.Context, state, detail string) error {
	return j.Records.Run(ctx, func(tx pgx.Tx) error {
		var d any
		if detail != "" {
			d = detail
		}
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state = $2, state_detail = $3, updated_at = now() WHERE transfer_id = $1`, j.TransferID, state, d)
		return err
	})
}
