// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// A clone from a snapshot of a database on two groups, against real instances of PostgreSQL 18 or 19 (design 12.5, tests T5 and T9 on the clone of a snapshot).

// stepLog records the kinds of the steps that reach the cluster.
type stepLog struct {
	mu    sync.Mutex
	kinds map[string]int
}

func (l *stepLog) add(kind string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.kinds == nil {
		l.kinds = map[string]int{}
	}
	l.kinds[kind]++
}

func (l *stepLog) count(kind string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.kinds[kind]
}

// cloneFromSnapshot asks for the clone like the HTTP layer does and waits for the task.
func (c *snapCluster) cloneFromSnapshot(id int64, name, mode string) (task.Task, error) {
	c.t.Helper()
	tk, err := c.o.CloneDatabase(context.Background(), clonesnap.CloneRequest{Source: "shop", Snapshot: id, Name: name, Mode: mode, Owner: "app"}, "su2")
	if err != nil {
		return task.Task{}, err
	}
	got := c.wait(tk.ID)
	c.o.wg.Wait()
	return got, nil
}

func (c *snapCluster) enableClone(extra func(*clonesnap.CloneUpdate)) {
	c.t.Helper()
	u := &clonesnap.CloneUpdate{Enabled: boolp(true), QuietSeconds: intp(20)}
	if extra != nil {
		extra(u)
	}
	if _, _, err := c.o.UpdateCloneSnapshotSettings(context.Background(), clonesnap.Update{Clone: u}); err != nil {
		c.t.Fatal(err)
	}
}

// The clone of a snapshot has the rows, the tables and the registry row of the snapshot and not what the live database has become; the live database is neither closed nor
// touched (no step of the closure reaches a server), the snapshot stays, and nothing private is left (T5, T9).
func TestIntegrationCloneFromSnapshot(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableClone(nil)
	snap, snapName := c.takeSnapshot("0123456789ab")
	c.changeShop()
	sys := c.in[11].Connect(t, sysdb.Database)
	// The live registry row moves on; the clone gets the one recorded with the snapshot.
	exec1(t, sys, `UPDATE kingres_cp.database_setting SET durability = 'async' WHERE database_name = 'shop'`)
	log := &stepLog{}
	c.o.closureNetOverride = &hookNet{closureNet: c.closureCluster, before: func(_ context.Context, _ closureGroup, req clonesnap.StepRequest) error {
		log.add(req.Kind)
		return nil
	}}
	tk, err := c.cloneFromSnapshot(snap, "shop_then", clonesnap.ModeData)
	if err != nil {
		t.Fatal(err)
	}
	if tk.State != task.Done {
		t.Fatalf("the clone: %s %+v", tk.State, tk.Error)
	}
	for _, k := range []string{clonesnap.StepDoor, clonesnap.StepQuiet, clonesnap.StepEnd, clonesnap.StepOpen, clonesnap.StepStamps} {
		if n := log.count(k); n != 0 {
			t.Errorf("a clone from a snapshot closes nothing, and the step %s was made %d times", k, n)
		}
	}
	if log.count(clonesnap.StepCopy) != 2 {
		t.Errorf("the copy was made %d times, once on each group", log.count(clonesnap.StepCopy))
	}
	for id, in := range c.in {
		if owner, lim, _, ok := dbRow(t, in.Connect(t, "postgres"), "shop_then"); !ok || owner != "app" || lim != 20 {
			t.Errorf("instance %d: the clone is owned by %q, limit %d, there %v", id, owner, lim, ok)
		}
		cc := in.Connect(t, "shop_then")
		var n int
		var extra bool
		if err := cc.QueryRow(ctx, `SELECT count(*) FROM items`).Scan(&n); err != nil || n != 100*id {
			t.Errorf("instance %d: the clone has %d rows (%v), the snapshot had %d", id, n, err, 100*id)
		}
		_ = cc.QueryRow(ctx, `SELECT to_regclass('extra') IS NOT NULL`).Scan(&extra)
		if extra {
			t.Errorf("instance %d: the clone has the table that was made after the snapshot", id)
		}
		_ = cc.Close(ctx)
		// The live database was not touched: it still has what was written after the snapshot, and it is open.
		if got := c.count(id, "shop"); got != 100*id+50 {
			t.Errorf("instance %d: the live database has %d rows", id, got)
		}
		// The snapshot is still hidden and still there.
		pc := in.Connect(t, "postgres")
		var allow bool
		if err := pc.QueryRow(ctx, `SELECT datallowconn FROM pg_database WHERE datname = $1`, snapName).Scan(&allow); err != nil || allow {
			t.Errorf("instance %d: the snapshot: allow %v %v", id, allow, err)
		}
	}
	c.requireOpen("after the clone from a snapshot")
	c.requireNoClones("after the clone from a snapshot")
	var dur, by string
	if err := sys.QueryRow(ctx, `SELECT durability, created_by FROM kingres_cp.database_setting WHERE database_name = 'shop_then'`).Scan(&dur, &by); err != nil || dur != "sync" || by != "su2" {
		t.Errorf("the registry row of the clone is %q by %q (%v): it is the one recorded with the snapshot", dur, by, err)
	}
	if err := sys.QueryRow(ctx, `SELECT durability FROM kingres_cp.database_setting WHERE database_name = 'shop'`).Scan(&dur); err != nil || dur != "async" {
		t.Errorf("the live registry row: %q %v", dur, err)
	}
	var from *int64
	var state string
	var closed *int
	if err := sys.QueryRow(ctx, `SELECT source_snapshot, state, closed_ms FROM kingres_cp.db_clone WHERE target_name = 'shop_then'`).Scan(&from, &state, &closed); err != nil || from == nil || *from != snap || state != "done" || closed != nil {
		t.Errorf("db_clone: %v %q %v %v", from, state, closed, err)
	}
	if kind, st, _, ok := c.rowOf(snap); !ok || kind != "manual" || st != "ready" {
		t.Errorf("the snapshot: %q %q %v", kind, st, ok)
	}
	if rec, err := c.o.readClosure(ctx, "shop"); err != nil || rec != nil {
		t.Errorf("a closure record: %+v %v", rec, err)
	}
	// The clone is a new database: its own secret is renewed only where the sharding extension is installed, and it is its own name in the registry of the cluster.
	var n int
	if err := sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.database_setting WHERE database_name IN ('shop', 'shop_then')`).Scan(&n); err != nil || n != 2 {
		t.Errorf("the registry rows: %d %v", n, err)
	}
}

// A structure-only clone from a snapshot is not held by clone.templateMaxBytes (the way to make a structure of a database that is above the limit), and it has the tables
// and no rows.
func TestIntegrationCloneFromSnapshotStructureAboveTheLimit(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableClone(func(u *clonesnap.CloneUpdate) { u.TemplateMaxBytes = int64p(1) })
	snap, _ := c.takeSnapshot("0123456789ab")
	// The live database is above the limit: a structure clone of it is refused.
	_, err := c.o.CloneDatabase(ctx, clonesnap.CloneRequest{Source: "shop", Name: "shop_live", Mode: clonesnap.ModeStructure, Owner: "app", AcknowledgeClosure: true}, "su2")
	if problemCode(err) != problem.Unprocessable {
		t.Errorf("a structure clone of the live database above the limit: %v", err)
	}
	tk, err := c.cloneFromSnapshot(snap, "shop_shape", clonesnap.ModeStructure)
	if err != nil {
		t.Fatal(err)
	}
	if tk.State != task.Done {
		t.Fatalf("the structure clone from a snapshot: %s %+v", tk.State, tk.Error)
	}
	for id, in := range c.in {
		cc := in.Connect(t, "shop_shape")
		var n int
		var has bool
		if err := cc.QueryRow(ctx, `SELECT count(*) FROM items`).Scan(&n); err != nil || n != 0 {
			t.Errorf("instance %d: the structure clone has %d rows (%v)", id, n, err)
		}
		_ = cc.QueryRow(ctx, `SELECT to_regclass('items') IS NOT NULL`).Scan(&has)
		if !has {
			t.Errorf("instance %d: the table is not there", id)
		}
		_ = cc.Close(ctx)
		if got := c.count(id, "shop"); got != 100*id {
			t.Errorf("instance %d: the live database has %d rows", id, got)
		}
	}
	c.requireNoClones("after the structure clone from a snapshot")
}

// The refusals, in the order of the answers: the part is off, the snapshot does not exist, the snapshot is not ready or is missing on a group, the cluster is not as it was,
// the snapshot has the ledger extension, the name is taken; none of them creates a task, a private copy or a row, and the live database stays open.
func TestIntegrationCloneFromSnapshotRefusals(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	sys := c.in[11].Connect(t, sysdb.Database)
	snap, snapName := c.takeSnapshot("0123456789ab")
	ask := func(name string) error {
		_, err := o.CloneDatabase(ctx, clonesnap.CloneRequest{Source: "shop", Snapshot: snap, Name: name, Owner: "app"}, "su2")
		return err
	}
	expect := func(why, name string, want problem.Code) {
		t.Helper()
		if err := ask(name); problemCode(err) != want {
			t.Errorf("%s: %v", why, err)
		}
		c.requireOpen(why)
		c.requireNoClones(why)
	}
	expect("clone is off", "shop_then", problem.CloneSnapshotDisabled)
	c.enableClone(nil)
	if _, err := o.CloneDatabase(ctx, clonesnap.CloneRequest{Source: "shop", Snapshot: snap + 100, Name: "shop_then", Owner: "app"}, "su2"); problemCode(err) != problem.NotFound {
		t.Errorf("a snapshot that does not exist: %v", err)
	}
	expect("a name that is taken", "shop", problem.AlreadyExists)
	expect("a private name", "kingres_clone_1_x", problem.ValidationFailed)
	// A failover or a change of the topology since the snapshot: the catalog of the clone would name old primaries.
	c.setFP(func(f *clonesnap.Fingerprint) { f.Term++ })
	expect("a change of the catalog term", "shop_then", problem.TopologyChanged)
	c.setFP(func(f *clonesnap.Fingerprint) { f.Term-- })
	// The map version is not compared (C-k).
	c.setFP(func(f *clonesnap.Fingerprint) { f.MapVersion += 5 })
	if tk, err := o.CloneDatabase(ctx, clonesnap.CloneRequest{Source: "shop", Snapshot: snap, Name: "shop_ok", Owner: "app"}, "su2"); err != nil {
		t.Errorf("a changed map version stops a clone: %v", err)
	} else if got := c.wait(tk.ID); got.State != task.Done {
		t.Errorf("the clone with a changed map version: %s %+v", got.State, got.Error)
	}
	c.o.wg.Wait()
	c.setFP(func(f *clonesnap.Fingerprint) { f.MapVersion -= 5 })
	// The ledger extension in the snapshot refuses a clone from it (7.4, C-c).
	exec1(t, sys, `UPDATE kingres_cp.db_snapshot SET settings = pg_catalog.jsonb_set(settings, '{extensions,kingres_ledger}', '"0.3"') WHERE id = $1`, snap)
	expect("the ledger extension in the snapshot", "shop_led", problem.LedgerInUse)
	exec1(t, sys, `UPDATE kingres_cp.db_snapshot SET settings = settings #- '{extensions,kingres_ledger}' WHERE id = $1`, snap)
	exec1(t, sys, `UPDATE kingres_cp.db_snapshot SET state = 'deleting' WHERE id = $1`, snap)
	expect("a snapshot that is not ready", "shop_nr", problem.SnapshotNotReady)
	exec1(t, sys, `UPDATE kingres_cp.db_snapshot SET state = 'ready' WHERE id = $1`, snap)
	exec1(t, c.in[12].Connect(t, "postgres"), `DROP DATABASE `+snapName)
	expect("a snapshot that is missing on a group", "shop_miss", problem.SnapshotNotReady)
	var n int
	if err := sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.db_clone WHERE target_name IN ('shop_then', 'shop_led', 'shop_nr', 'shop_miss')`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a refused clone left %d rows (%v)", n, err)
	}
}

// A copy that fails on the second group leaves nothing: the private copy of the first group is removed, no registry row is made, the source is untouched and the snapshot is
// still ready (a failure of the copy step, T9).
func TestIntegrationCloneFromSnapshotFailureLeavesNothing(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableClone(nil)
	snap, _ := c.takeSnapshot("0123456789ab")
	c.o.closureNetOverride = &hookNet{closureNet: c.closureCluster, before: func(_ context.Context, g closureGroup, req clonesnap.StepRequest) error {
		if req.Kind == clonesnap.StepCopy && g.Group == 2 {
			return closureErr(problem.Unprocessable, false, "the copy of group 2 failed on purpose")
		}
		return nil
	}}
	tk, err := c.cloneFromSnapshot(snap, "shop_then", clonesnap.ModeData)
	if err != nil {
		t.Fatal(err)
	}
	if tk.State != task.Failed || tk.Error == nil || !strings.Contains(tk.Error.Message, "on purpose") {
		t.Fatalf("the clone: %s %+v", tk.State, tk.Error)
	}
	c.requireNoClones("after a failed copy")
	c.requireOpen("after a failed copy")
	sys := c.in[11].Connect(t, sysdb.Database)
	var n int
	if err := sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.database_setting WHERE database_name = 'shop_then'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a registry row is left: %d %v", n, err)
	}
	var state string
	if err := sys.QueryRow(ctx, `SELECT state FROM kingres_cp.db_clone WHERE target_name = 'shop_then'`).Scan(&state); err != nil || state != "failed" {
		t.Errorf("db_clone: %q %v", state, err)
	}
	if _, st, _, ok := c.rowOf(snap); !ok || st != "ready" {
		t.Errorf("the snapshot: %q %v", st, ok)
	}
	for id := range c.in {
		if got := c.count(id, "shop"); got != 100*id {
			t.Errorf("instance %d: the live database has %d rows", id, got)
		}
	}
}

// The copy of a clone is the only one that may stay connectable: a copy of a going back is hidden, and Connectable is refused for any other private name or without a snapshot
// as the template (the fenced step).
func TestIntegrationCloneFromSnapshotConnectableIsFenced(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	snap, snapName := c.takeSnapshot("0123456789ab")
	_ = snap
	net := c.o.closureNet()
	topo, err := net.Topology(ctx)
	if err != nil {
		t.Fatal(err)
	}
	g := topo.groups()[0]
	for _, req := range []clonesnap.StepRequest{
		// Connectable without a snapshot as the template.
		{Kind: clonesnap.StepCopy, Database: "shop", Params: clonesnap.StepParams{Private: "kingres_clone_5_0123456789ab", Strategy: clonesnap.StrategyWalLog, Connectable: true}},
		// Connectable for the copy of a going back.
		{Kind: clonesnap.StepCopy, Database: snapName, Params: clonesnap.StepParams{Private: "kingres_snap_5_0123456789ab", Strategy: clonesnap.StrategyWalLog, FromSnapshot: true, Connectable: true}},
	} {
		if _, err := net.Step(ctx, g, req); err == nil {
			t.Errorf("%+v was accepted", req.Params)
		}
	}
	c.requireNoClones("after the refused copies")
}

func int64p(i int64) *int64 { return &i }
