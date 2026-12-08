// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// RecordsJournal is the Journal of one transfer over the tables of migration 0059 (rule R13: an object is written as planned before it is made).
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

// Mark implements Journal. A slot is marked dropped only while its record is still planned or created (fifth review N2), so a late sweep never overwrites
// a record that says left or that was closed already.
func (j RecordsJournal) Mark(ctx context.Context, o Object, state string) error {
	return j.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer_object SET state = $6, updated_at = now()
			WHERE transfer_id = $1 AND side = $2 AND kind = $3 AND name = $4 AND COALESCE(group_id, -1) = $5
			AND (kind <> 'slot' OR $6::text <> 'dropped' OR state IN ('planned', 'created'))`, j.TransferID, o.Side, o.Kind, o.Name, o.Group, state)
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

// ErrTransitionRefused is the error of a forward move (preparing, copying) of a transfer that was ended, abandoned or broken meanwhile: the run that asked must stop.
var ErrTransitionRefused = errors.New("livetransfer: the transfer was ended or abandoned meanwhile")

// forwardStates are the states that a run moves a transfer to as it goes on; they never replace an abandon, an end or a break (review N4).
var forwardStates = map[string]bool{StatePreparing: true, StateCopying: true, StateStreaming: true}

// Transition implements Journal: the state of the transfer and the code or sentence that goes with it (never a text of another server). A forward move is
// conditional on the transfer not being abandoning, ended or broken; the moves to abandoning and to an end are not.
func (j RecordsJournal) Transition(ctx context.Context, state, detail string) error {
	return j.Records.Run(ctx, func(tx pgx.Tx) error {
		var d any
		if detail != "" {
			d = detail
		}
		q := `UPDATE kingres_cp.live_transfer SET state = $2, state_detail = $3, updated_at = now() WHERE transfer_id = $1`
		if forwardStates[state] {
			q += ` AND state NOT IN ('abandoning', 'abandoned', 'failed', 'finished', 'expired', 'broken')`
		}
		tag, err := tx.Exec(ctx, q, j.TransferID, state, d)
		if err == nil && forwardStates[state] && tag.RowsAffected() == 0 {
			return ErrTransitionRefused
		}
		return err
	})
}
