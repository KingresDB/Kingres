// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
)

// RepairPartitionBounds runs kingres.repair_partition_bounds() (kingres_shard 0.16) in the databases of dbs that have user partitions of distributed tables: the
// catalog held the bound as the user wrote it, and a session with another DateStyle read another day in it. It is called after the extensions are updated on every
// server. It is best effort and idempotent: a partition that cannot be repaired stays as it is, is a finding of kingres.check_cluster() and is not retired by a
// time partition policy; the function can be run again by hand on the map group primary. The server that runs the upgrade need not hold that primary (a switchover or
// a failover may have moved it): it is then reached where the catalog names it.
func (o *Ops) RepairPartitionBounds(ctx context.Context, dbs []string) {
	if o.Service == nil {
		return
	}
	for _, db := range dbs {
		err := o.repairPartitionBounds(ctx, db)
		// the function waits a few seconds for its locks: a statement that held one is given time to end
		for try := 1; err != nil && try < 4 && ctx.Err() == nil; try++ {
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
				err = o.repairPartitionBounds(ctx, db)
			}
		}
		if err != nil {
			o.Log.Warn("the bounds of the partitions in the catalog could not be checked; run kingres.repair_partition_bounds() on the map group primary", "database", db, "error", err)
		}
	}
}

func (o *Ops) repairPartitionBounds(ctx context.Context, db string) error {
	c, err := o.mapGroupConn(ctx, db)
	if err != nil || c == nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var has bool
	if err := c.QueryRow(ctx, `SELECT pg_catalog.to_regprocedure('kingres.repair_partition_bounds()') IS NOT NULL AND EXISTS (SELECT 1 FROM kingres.dist_partition)`).Scan(&has); err != nil {
		// a database that has the extension but no catalog of partitions
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "42P01" {
			return nil
		}
		return err
	}
	if !has {
		return nil
	}
	rows, err := c.Query(ctx, `SELECT parent::pg_catalog.text, partition_name::pg_catalog.text, result, detail FROM kingres.repair_partition_bounds()`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var table, partition, result, detail string
		if err := rows.Scan(&table, &partition, &result, &detail); err != nil {
			return err
		}
		if result == "repaired" {
			o.Log.Info("the bound of a partition in the catalog was written from its leaves", "database", db, "table", table, "partition", partition, "detail", detail)
		} else {
			o.Log.Warn("the bound of a partition in the catalog is left as it is", "database", db, "table", table, "partition", partition, "detail", detail)
		}
	}
	return rows.Err()
}

// mapGroupConn connects to database db of the map group primary: through the connection of this server when that is the primary, to the host and port that its
// catalog names otherwise. It answers nil and no error where there is nothing to repair: the database has no usable sharding extension, or its catalog names no
// map group primary (a database that is not sharded).
func (o *Ops) mapGroupConn(ctx context.Context, db string) (*pgx.Conn, error) {
	c, err := o.Service.ServiceConn(ctx, db)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = c.Close(context.WithoutCancel(ctx))
		}
	}()
	if ok, err := extUsable(ctx, c, extguard.Shard); err != nil || !ok {
		return nil, err
	}
	var here bool
	var host string
	var port int
	err = c.QueryRow(ctx, `SELECT NOT pg_catalog.pg_is_in_recovery() AND EXISTS (SELECT 1 FROM kingres.local_node l WHERE l.node_id OPERATOR(pg_catalog.=) n.node_id), n.host::pg_catalog.text, n.port
		FROM kingres.node n WHERE n.group_id OPERATOR(pg_catalog.=) 0 AND n.role OPERATOR(pg_catalog.=) 'primary' AND n.is_active`).Scan(&here, &host, &port)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	case here:
		keep = true
		return c, nil
	}
	rc, ok := o.Service.(remoteConnector)
	if !ok {
		return nil, fmt.Errorf("the map group primary is %s:%d, which cannot be reached from here", host, port)
	}
	return rc.RemoteConn(ctx, host, port, db)
}
