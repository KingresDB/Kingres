// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
)

// cdcNodes is the cluster side of the guard operations (cdckeeper.Nodes and the owner read of the release): a server is the primary of a shard group, named by its server id or,
// for the hook of a rebalance, "group:<n>"; the statements of a node run in one transaction with the router off, as the service role.
type cdcNodes struct {
	topology func(ctx context.Context) (api.ReplicationTopology, error)
	// dial opens a connection to the active primary of a group in a database (pgstore.Store.ConnectGroupPrimary).
	dial func(ctx context.Context, group int32, database string) (*pgx.Conn, error)
	// service opens a service connection to this cluster's router in a database (the sharding layer propagates what is run on it).
	service func(ctx context.Context, database string) (*pgx.Conn, error)
}

func (n *cdcNodes) groups(ctx context.Context) (map[string]int32, []string, error) {
	topo, err := n.topology(ctx)
	if err != nil {
		return nil, nil, err
	}
	byServer := map[string]int32{}
	var order []string
	for _, g := range topo.Groups {
		if g.Primary == nil {
			continue
		}
		byServer[g.Primary.ServerID] = g.ID
		order = append(order, g.Primary.ServerID)
	}
	return byServer, order, nil
}

// Servers lists the server of every group primary.
//
// A group without a primary (its server is down and the failover has not promoted a standby yet) is a server that cannot be read, not a server that holds nothing: the
// answer is an error, so that the audit of the guard is unknown for the pass. Without it the one server that holds a local table of a mirror is left out, the others
// show the table as missing and the alert "the write guard is broken" is raised for a server that is only down.
func (n *cdcNodes) Servers(ctx context.Context, _ string) ([]string, error) {
	topo, err := n.topology(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range topo.Groups {
		if g.Primary == nil {
			return nil, fmt.Errorf("the group %d has no primary now; repeat after its failover has promoted a standby, or remove the group if its servers are gone for good", g.ID)
		}
	}
	_, order, err := n.groups(ctx)
	return order, err
}

func (n *cdcNodes) groupOf(ctx context.Context, server string) (int32, error) {
	if g, ok := strings.CutPrefix(server, "group:"); ok {
		id, err := strconv.ParseInt(g, 10, 32)
		if err != nil {
			return 0, fmt.Errorf("a bad group name %q", server)
		}
		return int32(id), nil
	}
	by, _, err := n.groups(ctx)
	if err != nil {
		return 0, err
	}
	g, ok := by[server]
	if !ok {
		return 0, fmt.Errorf("the server %s is not the primary of a group", server)
	}
	return g, nil
}

func (n *cdcNodes) conn(ctx context.Context, database, server string) (*pgx.Conn, error) {
	g, err := n.groupOf(ctx, server)
	if err != nil {
		return nil, err
	}
	return n.dial(ctx, g, database)
}

// Observe reads the guard on one server.
func (n *cdcNodes) Observe(ctx context.Context, database, server string, mirrorID int64, tables []cdcguard.Table) (cdcguard.Obs, error) {
	c, err := n.conn(ctx, database, server)
	if err != nil {
		return cdcguard.Obs{}, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return cdcguard.Observe(ctx, c, server, mirrorID, tables)
}

// Exec runs the statements on one server in one transaction with the router off.
func (n *cdcNodes) Exec(ctx context.Context, database, server string, stmts []string) error {
	c, err := n.conn(ctx, database, server)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	tx, err := c.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "SET LOCAL kingres_shard.enable_routing = off"); err != nil {
		return err
	}
	for _, s := range stmts {
		if _, err := tx.Exec(ctx, s); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// Router runs the statements one by one through the router.
func (n *cdcNodes) Router(ctx context.Context, database string, stmts []string) error {
	c, err := n.service(ctx, database)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	for _, s := range stmts {
		if _, err := c.Exec(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// TableOwner reads the owner of a table through the router; "" when the table does not exist.
func (n *cdcNodes) TableOwner(ctx context.Context, database, schema, table string) (string, error) {
	c, err := n.service(ctx, database)
	if err != nil {
		return "", err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var owner string
	err = c.QueryRow(ctx, `SELECT pg_catalog.pg_get_userbyid(c.relowner) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2`, schema, table).Scan(&owner)
	if err == pgx.ErrNoRows {
		return "", nil
	}
	return owner, err
}
