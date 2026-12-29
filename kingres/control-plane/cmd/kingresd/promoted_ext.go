// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// shardPackage is what an instance says about kingres_shard: the release of the library that its server runs, the default version of the package and the version that
// database has installed ("" when it has none).
type shardPackage struct{ library, def, installed string }

func readShardPackage(ctx context.Context, c *pgx.Conn) (p shardPackage, err error) {
	err = c.QueryRow(ctx, `SELECT COALESCE((SELECT default_version FROM pg_catalog.pg_available_extensions WHERE name = 'kingres_shard'), ''),
		COALESCE((SELECT extversion FROM pg_catalog.pg_extension WHERE extname = 'kingres_shard'), '')`).Scan(&p.def, &p.installed)
	if err != nil || p.installed == "" {
		return p, err
	}
	err = c.QueryRow(ctx, `SELECT kingres.version()`).Scan(&p.library)
	return p, err
}

// promotionBlocker says why kingres.promote_node, run where here was read, will refuse a standby that there was read from: it wants the node to run the same release of the
// library and kingres_shard at the version of that library. "" when nothing is known to stand in the way (the version of the node is brought up after its promotion).
func promotionBlocker(server string, here, there shardPackage) string {
	switch {
	case here.installed == "" || there.installed == "":
		return ""
	case there.library != here.library:
		return fmt.Sprintf("server %s runs KingresDB %s and the server of the map group primary runs %s: it cannot be made a primary until both run the same release", server, there.library, here.library)
	case there.installed != here.def && there.def != here.def:
		return fmt.Sprintf("server %s offers kingres_shard %s and the server of the map group primary %s: it cannot be made a primary until both have the same package", server, there.def, here.def)
	}
	return ""
}

// ensureShardCurrentAt brings kingres_shard of database db on the promoted primary at host:port to the version that kingres.promote_node, run over here, expects of it: the
// default version of the package of here's server, and only when the promoted server's package has that same default (a server of another release is left as it is, and
// promote_node says why it refuses it). A version that the library works with is left as it is (ops.UpdateExtensionOnConn).
func ensureShardCurrentAt(ctx context.Context, svc *cluster.Service, here *pgx.Conn, db, host string, port int) (from, to string, err error) {
	h, err := readShardPackage(ctx, here)
	if err != nil {
		return "", "", err
	}
	there, err := svc.RemoteConn(ctx, host, port, db)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = there.Close(context.WithoutCancel(ctx)) }()
	t, err := readShardPackage(ctx, there)
	if err != nil || t.installed == "" || t.def != h.def {
		return "", "", err
	}
	return ops.UpdateExtensionOnConn(ctx, there, ops.ExtShard)
}

// EnsureExtensionCurrentAt is ensureShardCurrentAt for a promotion that the leader makes (planned switchover, restore of the preferred primaries, failover of a group).
func (c *foCatalog) EnsureExtensionCurrentAt(ctx context.Context, db, host string, port int) (from, to string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	here, err := c.svc.ServiceConn(ctx, db)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = here.Close(context.WithoutCancel(ctx)) }()
	return ensureShardCurrentAt(ctx, c.svc, here, db, host, port)
}

// PromotionBlocker is promotionBlocker for the standby at host:port, asked before a planned switchover stops anything.
func (c *foCatalog) PromotionBlocker(ctx context.Context, host string, port int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	here, err := c.svc.ServiceConn(ctx, sysdb.Database)
	if err != nil {
		return "", err
	}
	defer func() { _ = here.Close(context.WithoutCancel(ctx)) }()
	h, err := readShardPackage(ctx, here)
	if err != nil {
		return "", err
	}
	there, err := c.svc.RemoteConn(ctx, host, port, sysdb.Database)
	if err != nil {
		return "", err
	}
	defer func() { _ = there.Close(context.WithoutCancel(ctx)) }()
	t, err := readShardPackage(ctx, there)
	if err != nil {
		return "", err
	}
	return promotionBlocker(host, h, t), nil
}
