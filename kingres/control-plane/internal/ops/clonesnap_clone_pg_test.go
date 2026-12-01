// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The task database.clone on two groups (two instances behind one Ops), against real instances of PostgreSQL 18 or 19.

type cloneCluster struct {
	*closureCluster
}

func newCloneCluster(t *testing.T) *cloneCluster {
	t.Helper()
	c := &cloneCluster{newClosureCluster(t, nil)}
	o := c.o
	ctx := context.Background()
	if _, _, err := o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{Clone: &clonesnap.CloneUpdate{Enabled: boolp(true), QuietSeconds: intp(20)}}); err != nil {
		t.Fatal(err)
	}
	for id, in := range c.in {
		sc := in.Connect(t, "postgres")
		exec1(t, sc, `CREATE ROLE reader NOLOGIN`)
		exec1(t, sc, `GRANT CONNECT ON DATABASE shop TO reader`)
		exec1(t, sc, `ALTER DATABASE shop SET work_mem = '5MB'`)
		d := in.Connect(t, "shop")
		exec1(t, d, `CREATE TABLE items (id int PRIMARY KEY, v text)`)
		exec1(t, d, `GRANT SELECT ON items TO app`)
		exec1(t, d, `INSERT INTO items SELECT g, 'g' || $1::int FROM generate_series(1, $2::int) g`, id, 100*id)
		_ = d.Close(ctx)
	}
	sys := c.in[11].Connect(t, sysdb.Database)
	exec1(t, sys, `INSERT INTO kingres_cp.database_setting (database_name, sharding_enabled, durability, ledger_mode, created_by) VALUES ('shop', false, 'sync', 'off', 'admin')`)
	exec1(t, sys, `INSERT INTO kingres_cp.config_value (level, scope_id, name, value, revision, updated_by) VALUES ('database', 'shop', 'work_mem', '5MB', 1, 'admin')`)
	defs := []task.Definition{o.cloneDefinition(), o.reopenDefinition()}
	eng, err := task.NewEngine(task.NewMemStore(), defs, task.Options{Holder: "h", Lease: time.Minute, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	o.SetEngine(eng)
	c.eng = eng
	return c
}

func (c *cloneCluster) input() cloneInput {
	return cloneInput{
		closureInput: closureInput{Database: "shop_clone", Source: "shop", Nonce: "0123456789ab", Reason: clonesnap.ReasonClone},
		Mode:         clonesnap.ModeData, Owner: "app", CopyGrants: true, CopySettings: true, Actor: "admin", Servers: []string{"a"},
		Choices: []cloneChoice{
			{Group: 1, Server: "a", Instance: 11, Strategy: clonesnap.StrategyFileCopy, Method: clonesnap.MethodCopy},
			{Group: 2, Server: "a", Instance: 12, Strategy: clonesnap.StrategyWalLog},
		},
	}
}

func (c *cloneCluster) run(in cloneInput) task.Task {
	c.t.Helper()
	tk, err := c.eng.Submit(context.Background(), KindDatabaseClone, task.Subject{Type: "database", ID: in.Database}, in, "admin")
	if err != nil {
		c.t.Fatal(err)
	}
	// A task that does not end (a step that is tried again for ever) is a failure of the test and not a hang of the run: the run has its own time.
	ctx, cancel := context.WithTimeout(context.Background(), cloneRunLimit)
	defer cancel()
	_ = c.eng.RunNow(ctx, tk.ID, nil)
	got, err := c.eng.Get(context.Background(), tk.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	if got.State != task.Done && got.State != task.Failed {
		c.t.Fatalf("the clone did not end within %s: state %s, detail %q", cloneRunLimit, got.State, got.Detail)
	}
	return got
}

// dbRow reads what the catalog of an instance says about a database; ok is false when it is not there.
func dbRow(t *testing.T, c *pgx.Conn, name string) (owner string, lim int, comment string, ok bool) {
	t.Helper()
	var cm *string
	err := c.QueryRow(context.Background(), `SELECT pg_catalog.pg_get_userbyid(datdba), datconnlimit, pg_catalog.shobj_description(oid, 'pg_database') FROM pg_catalog.pg_database WHERE datname = $1`, name).Scan(&owner, &lim, &cm)
	if err != nil {
		return "", 0, "", false
	}
	if cm != nil {
		comment = *cm
	}
	return owner, lim, comment, true
}

func (c *cloneCluster) noPrivateLeft() {
	c.t.Helper()
	for id, in := range c.in {
		pc := in.Connect(c.t, "postgres")
		rows, err := pc.Query(context.Background(), `SELECT datname FROM pg_catalog.pg_database WHERE datname LIKE 'kingres\_clone\_%'`)
		if err != nil {
			c.t.Fatal(err)
		}
		for rows.Next() {
			var n string
			_ = rows.Scan(&n)
			c.t.Errorf("instance %d: the private copy %s is left", id, n)
		}
		rows.Close()
	}
}

func TestIntegrationCloneDataTwoGroups(t *testing.T) {
	c := newCloneCluster(t)
	ctx := context.Background()
	var during atomic.Int32
	closureWatchEvery = 200 * time.Millisecond
	defer func() { closureWatchEvery = time.Second }()
	tk := c.run(c.input())
	if tk.State != task.Done {
		t.Fatalf("the clone: %s %+v", tk.State, tk.Error)
	}
	_ = during
	for id, in := range c.in {
		pc := in.Connect(t, "postgres")
		owner, lim, comment, ok := dbRow(t, pc, "shop_clone")
		if !ok || owner != "app" || lim != 20 || comment != "my shop" {
			t.Errorf("instance %d: the clone is %q limit %d comment %q ok %v", id, owner, lim, comment, ok)
		}
		// The rows of each group are the rows of that group's source.
		cc, err := appConn(ctx, in, "shop_clone")
		if err != nil {
			t.Fatalf("instance %d: the owner of the clone cannot connect: %v", id, err)
		}
		var n int
		if err := cc.QueryRow(ctx, `SELECT count(*) FROM items WHERE v = 'g' || $1::int`, id).Scan(&n); err != nil || n != 100*id {
			t.Errorf("instance %d: the rows of the clone: %d %v", id, n, err)
		}
		_ = cc.Close(ctx)
		// The grants and the settings of the source are on the clone.
		var work *string
		_ = pc.QueryRow(ctx, `SELECT (SELECT c FROM pg_catalog.unnest(s.setconfig) c WHERE c LIKE 'work_mem=%') FROM pg_catalog.pg_db_role_setting s JOIN pg_catalog.pg_database d ON d.oid = s.setdatabase WHERE d.datname = 'shop_clone' AND s.setrole = 0`).Scan(&work)
		if work == nil || *work != "work_mem=5MB" {
			t.Errorf("instance %d: the settings of the clone: %v", id, work)
		}
		var reader bool
		_ = pc.QueryRow(ctx, `SELECT pg_catalog.has_database_privilege('reader', 'shop_clone', 'CONNECT')`).Scan(&reader)
		if !reader {
			t.Errorf("instance %d: the grant on the clone is missing", id)
		}
	}
	c.noPrivateLeft()
	c.requireOpen("after the clone")
	// The registry, the row of the clone and the closure record.
	sys := c.in[11].Connect(t, sysdb.Database)
	var by, state string
	var closed *int
	if err := sys.QueryRow(ctx, `SELECT created_by FROM kingres_cp.database_setting WHERE database_name = 'shop_clone'`).Scan(&by); err != nil || by != "admin" {
		t.Errorf("the registry row of the clone: %q %v", by, err)
	}
	var scope string
	if err := sys.QueryRow(ctx, `SELECT scope_id FROM kingres_cp.config_value WHERE level = 'database' AND scope_id = 'shop_clone' AND name = 'work_mem'`).Scan(&scope); err != nil {
		t.Errorf("the configuration of the database is not copied: %v", err)
	}
	if err := sys.QueryRow(ctx, `SELECT state, closed_ms FROM kingres_cp.db_clone WHERE target_name = 'shop_clone'`).Scan(&state, &closed); err != nil || state != "done" || closed == nil {
		t.Errorf("db_clone: %q %v %v", state, closed, err)
	}
	if rec, err := c.o.readClosure(ctx, "shop"); err != nil || rec != nil {
		t.Errorf("the closure record is left: %+v %v", rec, err)
	}
	if got := tk.Mark; got != cloneCommitMark(importdb.ClonePrefix+strconv.FormatInt(tk.ID, 10)+"_0123456789ab") {
		t.Errorf("the commit mark: %q", got)
	}
}

// A name that is taken at the moment of the rename, and a database at the private name that is not ours, each fail the task without touching the other database, and the
// source is open and no private copy is left.
func TestIntegrationCloneFailuresLeaveNothing(t *testing.T) {
	c := newCloneCluster(t)
	ctx := context.Background()
	// A database of the final name that appears on the second instance after the check of the request: the rename of that group is refused (errDatabaseExists), the
	// first group's rename is put back and both private copies are removed.
	exec1(t, c.in[12].Connect(t, "postgres"), `CREATE DATABASE shop_clone`)
	in := c.input()
	tk := c.run(in)
	if tk.State != task.Failed {
		t.Fatalf("a final name that is taken on one group: %s %+v", tk.State, tk.Error)
	}
	for id, inst := range c.in {
		pc := inst.Connect(t, "postgres")
		_, _, comment, ok := dbRow(t, pc, "shop_clone")
		if id == 11 && ok {
			t.Errorf("instance 11: the final name is taken after the failure (%q)", comment)
		}
		if id == 12 && (!ok || comment != "") {
			t.Errorf("instance 12: the database that was there before is not as it was: ok %v comment %q", ok, comment)
		}
	}
	c.noPrivateLeft()
	c.requireOpen("after a failed clone")
	var state string
	sys := c.in[11].Connect(t, sysdb.Database)
	if err := sys.QueryRow(ctx, `SELECT state FROM kingres_cp.db_clone ORDER BY id DESC LIMIT 1`).Scan(&state); err != nil || state != "failed" {
		t.Errorf("db_clone after a failure: %q %v", state, err)
	}
	var n int
	_ = sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.database_setting WHERE database_name = 'shop_clone'`).Scan(&n)
	if n != 0 {
		t.Errorf("the registry row of a failed clone is left")
	}
	// A copy that fails on the second group leaves the source open and removes the copy that the first group made.
	exec1(t, c.in[12].Connect(t, "postgres"), `DROP DATABASE shop_clone`)
	in = c.input()
	in.Nonce = "ba9876543210"
	in.Choices[1].Strategy = "bogus"
	tk = c.run(in)
	if tk.State != task.Failed {
		t.Fatalf("a copy that fails on one group: %s %+v", tk.State, tk.Error)
	}
	c.noPrivateLeft()
	c.requireOpen("after a copy that failed on one group")
	_ = problem.Conflict
}
