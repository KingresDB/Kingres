// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend_test

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradebackend"
)

// The reads of the catalog port against the tables of the system database: every statement runs, and says what the rows say.
func TestTheSystemCatalogReadsTheTablesOfTheLeader(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	c := upgradebackend.SysCatalog{DB: conn}
	exec := func(sql string, a ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// an empty cluster: nothing is wrong
	if g, err := c.Groups(ctx); err != nil || len(g) != 0 {
		t.Fatalf("%v %v", g, err)
	}
	if fo, err := c.FailoverRunning(ctx); err != nil || fo {
		t.Fatalf("%v %v", fo, err)
	}
	if n, err := c.CriticalAlerts(ctx); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	if k, err := c.ActiveTaskKinds(ctx); err != nil || len(k) != 0 {
		t.Fatalf("%v %v", k, err)
	}
	// two groups: 1 has a ready standby that streams, 2 has a standby that must be rebuilt; the databases commit synchronously
	exec(`INSERT INTO kingres_cp.database_setting (database_name, sharding_enabled, durability, ledger_mode, created_by) VALUES ('shop', true, 'sync', 'off', 't')`)
	exec(`INSERT INTO kingres_cp.standby (group_id, server_id, primary_server, instance_id, slot_name, state) VALUES (1, 'b', 'a', 2, 's1', 'ready'), (2, 'a', 'b', 3, 's2', 'ready')`)
	exec(`UPDATE kingres_cp.standby SET needs_rebuild = true WHERE group_id = 2`)
	exec(`INSERT INTO kingres_cp.group_replication_state (group_id, primary_server, sync_streaming) VALUES (1, 'a', true), (2, 'b', false)`)
	g, err := c.Groups(ctx)
	if err != nil || len(g) != 2 || !g[0].SynchronousCommit || !g[0].HasSynchronousStandby || !g[0].StandbyInSync || g[1].HasSynchronousStandby || g[1].StandbyInSync {
		t.Fatalf("%+v %v", g, err)
	}
	// a group that the sharding catalog knows and the leader has no record of (no standby: the group whose restart is an outage) is listed too; a standby node and an inactive
	// primary are not groups of their own
	exec(`CREATE SCHEMA kingres`)
	exec(`CREATE TABLE kingres.node (group_id integer NOT NULL, role text NOT NULL, is_active boolean NOT NULL, host text, node_id integer)`)
	exec(`INSERT INTO kingres.node VALUES (1, 'primary', true), (7, 'primary', true), (8, 'standby', true), (9, 'primary', false)`)
	g, err = c.Groups(ctx)
	if err != nil || len(g) != 3 || g[2].ID != 7 || g[2].HasSynchronousStandby || g[2].StandbyInSync {
		t.Fatalf("with the sharding catalog: %+v %v", g, err)
	}
	// the replication of a server: a runs group 1 (streaming) and holds the standby of group 2 (to rebuild); b runs group 2 (not streaming)
	if ok, held, detail, err := c.ServerReplication(ctx, "a"); err != nil || ok || !held || !strings.Contains(detail, "2") {
		t.Errorf("a: %v %v %q %v", ok, held, detail, err)
	}
	if ok, _, detail, err := c.ServerReplication(ctx, "b"); err != nil || ok || detail == "" {
		t.Errorf("b: %v %q %v", ok, detail, err)
	}
	exec(`UPDATE kingres_cp.standby SET needs_rebuild = false`)
	exec(`UPDATE kingres_cp.group_replication_state SET sync_streaming = true`)
	if ok, held, _, err := c.ServerReplication(ctx, "a"); err != nil || !ok || !held {
		t.Errorf("a after: %v %v %v", ok, held, err)
	}
	// alerts, tasks
	exec(`INSERT INTO kingres_cp.alert (severity, kind, subject, message) VALUES ('critical', 'leaseLost', 'server:a', 'm'), ('warning', 'versionMismatch', 'cluster', 'm')`)
	if n, _ := c.CriticalAlerts(ctx); n != 1 {
		t.Errorf("%d critical alerts", n)
	}
	if lost, err := c.LeaseLost(ctx); err != nil || !lost {
		t.Errorf("%v %v", lost, err)
	}
	if _, held, _, _ := c.ServerReplication(ctx, "a"); held {
		t.Error("the lease of a is lost")
	}
	if _, held, _, _ := c.ServerReplication(ctx, "b"); !held {
		t.Error("the lease of b is not lost")
	}
	exec(`UPDATE kingres_cp.alert SET cleared_at = now()`)
	if lost, _ := c.LeaseLost(ctx); lost {
		t.Error("a cleared alert counts")
	}
	exec(`INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by) VALUES ('server.failover', 'running', 'server', 'a', 't'), ('rebalance', 'done', 'cluster', 'r', 't'), ('ledger.key.rotate', 'paused', 'ledger', 'k', 't')`)
	if k, err := c.ActiveTaskKinds(ctx); err != nil || strings.Join(k, ",") != "ledger.key.rotate,server.failover" {
		t.Errorf("%v %v", k, err)
	}
	if fo, _ := c.FailoverRunning(ctx); !fo {
		t.Error("a running failover is not seen")
	}
}
