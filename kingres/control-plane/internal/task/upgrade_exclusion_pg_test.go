// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Migration 0048 (phase 19): while the state of the cluster is mixed, the kinds that change the layout, the tables, the extensions or the
// membership by an addition are refused by the database (KX010), a run for another target is refused (KX011), and the allow-list is not refused.
func TestTheUpgradeStateExcludesTasksInTheDatabase(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	st := task.NewPGStore(conn)
	n := 0
	create := func(kind string, input string) (task.Task, error) {
		n++
		return st.Create(ctx, task.Task{Kind: kind, SubjectType: "x", SubjectID: kind + string(rune('a'+n)), Input: []byte(input), CreatedAt: time.Now().UTC(), CreatedBy: "u"})
	}
	// state none: nothing is refused
	for _, k := range []string{"rebalance", "extension.install", "config.restart", "server.add"} {
		tk, err := create(k, `{}`)
		if err != nil {
			t.Fatalf("%s in the state none: %v", k, err)
		}
		if _, err := conn.Exec(ctx, `UPDATE kingres_cp.task SET state = 'done' WHERE id = $1`, tk.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'mixed', target = '0.3.0', started_at = now()`); err != nil {
		t.Fatal(err)
	}
	var x *task.ExcludedError
	for _, k := range []string{"rebalance", "bucket.split", "schema.move", "table.distribute", "table.alter", "table.import", "database.import", "database.create", "server.add", "config.restart",
		"preload.update", "extension.install", "extension.update", "extension.remove", "ledger.upgrade",
		"database.clone", "database.snapshot.create", "database.snapshot.revert", "database.snapshot.delete", "table.snapshot.create", "table.snapshot.revert",
		"table.snapshot.delete", "backup.restore.table", "backup.restore.database", "backup.verify", "backup.enable"} {
		_, err := create(k, `{}`)
		if !errors.As(err, &x) || x.Other != "0.3.0" || x.Problem().Code != "cluster_upgrade_in_progress" {
			t.Errorf("%s in the state mixed: %v", k, err)
		}
	}
	// the allow-list
	for _, k := range []string{"database.reopen", "server.failover", "replication.restorePreferredPrimaries", "server.remove", "server.leave", "config.apply", "ledger.verify", "upgrade.fetch", "certificate.renew"} {
		tk, err := create(k, `{}`)
		if err != nil {
			t.Errorf("%s is on the allow-list: %v", k, err)
			continue
		}
		if _, err := conn.Exec(ctx, `UPDATE kingres_cp.task SET state = 'done' WHERE id = $1`, tk.ID); err != nil {
			t.Fatal(err)
		}
	}
	// a run for the same target is the way to finish; a run for another target is refused (KX011)
	if _, err := create("cluster.upgrade", `{"version":"0.4.0"}`); !errors.As(err, &x) || x.Problem().Code != "cluster_upgrade_in_progress" {
		t.Errorf("a run for another target: %v", err)
	}
	same, err := create("cluster.upgrade", `{"version":"0.3.0"}`)
	if err != nil {
		t.Fatalf("a run for the same target: %v", err)
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.task SET state = 'failed' WHERE id = $1`, same.ID); err != nil {
		t.Fatal(err)
	}
	// a paused task of a refused kind that is resumed is refused too (the state changed after it was made)
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'none', target = NULL, started_at = NULL`); err != nil {
		t.Fatal(err)
	}
	p, err := create("rebalance", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.task SET state = 'paused' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'mixed', target = '0.3.0', started_at = now()`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.task SET state = 'pending' WHERE id = $1`, p.ID); err == nil {
		t.Error("a paused rebalance was resumed in the state mixed")
	}
	// the state row is one row, and a mixed state has a target
	if _, err := conn.Exec(ctx, `INSERT INTO kingres_cp.cluster_upgrade_state (singleton) VALUES (false)`); err == nil {
		t.Error("a second state row")
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET target = NULL`); err == nil {
		t.Error("a mixed state without a target")
	}
}
