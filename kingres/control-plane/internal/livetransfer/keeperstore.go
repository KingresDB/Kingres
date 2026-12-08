// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// KeeperRecords is the KeeperStore over the tables of migration 0059 in the system database. Its SQL is the part of the keeper that reads and writes
// records; the readers of the groups and of the servers are adapters of the cluster wiring.
type KeeperRecords struct {
	Records Records
}

var _ KeeperStore = KeeperRecords{}

// Settings reads the settings of the feature.
func (k KeeperRecords) Settings(ctx context.Context) (api.LiveTransferSettings, error) {
	var set api.LiveTransferSettings
	err := k.Records.Run(ctx, func(tx pgx.Tx) error {
		var err error
		set, err = Load(ctx, tx)
		return err
	})
	return set, err
}

// Transfers lists the outgoing transfers that are not over, and the ended ones that still have an object in the state left.
func (k KeeperRecords) Transfers(ctx context.Context) ([]TransferRow, error) {
	var out []TransferRow
	err := k.Records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT t.transfer_id, t.state, t.updated_at, t.created_at, t.expires_at,
				(SELECT count(*) FROM kingres_cp.live_transfer_object o WHERE o.transfer_id = t.transfer_id AND NOT (o.side = 'target' AND (o.kind IN ('table', 'sequence', 'type', 'domain') OR (o.kind = 'subscription' AND o.state = 'left')))
				   AND (o.state = 'left' OR (t.state = ANY ($1) AND o.state IN ('created', 'planned')))),
				CASE WHEN t.progress #>> '{sequences,ok}' = 'false' THEN coalesce(t.progress #>> '{sequences,result}', 'failed') ELSE '' END
			FROM kingres_cp.live_transfer t
			WHERE t.direction = 'out'
			  AND (t.state <> ALL ($1) OR EXISTS (SELECT 1 FROM kingres_cp.live_transfer_object o WHERE o.transfer_id = t.transfer_id AND NOT (o.side = 'target' AND (o.kind IN ('table', 'sequence', 'type', 'domain') OR (o.kind = 'subscription' AND o.state = 'left')))
			        AND (o.state = 'left' OR o.state IN ('created', 'planned'))))
			ORDER BY t.transfer_id`, EndStates)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r TransferRow
			var expires *time.Time
			if err := rows.Scan(&r.ID, &r.State, &r.StateSince, &r.CreatedAt, &expires, &r.Left, &r.SequencesFailed); err != nil {
				return err
			}
			if expires != nil {
				r.ExpiresAt = *expires
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// Objects reads what a transfer made; an object that is not of one group has Group -1.
func (k KeeperRecords) Objects(ctx context.Context, transferID int64) ([]Object, error) {
	var out []Object
	err := k.Records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT side, kind, name, group_id, remote_oid, state FROM kingres_cp.live_transfer_object WHERE transfer_id = $1 ORDER BY object_id`, transferID)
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
			if oid != nil {
				o.OID = uint32(*oid)
			}
			if group != nil {
				o.Group = *group
			}
			out = append(out, o)
		}
		return rows.Err()
	})
	return out, err
}

// Connections reads the saved connections with the time of their last use.
func (k KeeperRecords) Connections(ctx context.Context) ([]ConnectionFacts, error) {
	var out []ConnectionFacts
	err := k.Records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT connection_id, purpose, last_used_at, created_at FROM kingres_cp.transfer_connection ORDER BY connection_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c ConnectionFacts
			var used *time.Time
			if err := rows.Scan(&c.ID, &c.Purpose, &used, &c.CreatedAt); err != nil {
				return err
			}
			if used != nil {
				c.LastUsedAt = *used
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// Break sets the state broken with a code, only for a transfer that is in an active state (a finished or abandoned one is left as it is).
func (k KeeperRecords) Break(ctx context.Context, transferID int64, code string) error {
	return k.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state = 'broken', state_detail = $2, updated_at = now()
			WHERE transfer_id = $1 AND state <> ALL ($3) AND state <> 'broken'`, transferID, code, EndStates)
		return err
	})
}
