// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// liveGate is the gate of the switch liveTransfer.enabled: the one that was set, or the one that counts the transfers in the system
// database and finds no shared credential store (so the feature cannot be switched on until one exists).
func (o *Ops) liveGate() livetransfer.Gate {
	if o.LiveGate != nil {
		return o.LiveGate
	}
	return livetransfer.RecordsGate{Records: livetransfer.Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
		return o.asService(ctx, sysdb.Database, f)
	}}}
}

// SystemTx runs f in a transaction of the service role on the system database: the records of the live transfer are read and written
// through it.
func (o *Ops) SystemTx(ctx context.Context, f func(tx pgx.Tx) error) error {
	return o.asService(ctx, sysdb.Database, f)
}

// RoleOID returns the OID of a role of the cluster by name (a record names its maker by name and by OID).
func (o *Ops) RoleOID(ctx context.Context, name string) (int64, error) {
	var oid int64
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT oid::bigint FROM pg_catalog.pg_roles WHERE rolname = $1`, name).Scan(&oid)
	})
	return oid, err
}
