// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Going back to a snapshot of a database on two groups (two instances behind one Ops), against real instances of PostgreSQL 18 or 19 (design 13, tests T12, T13, T28, T30
// and T32 as far as one server allows).

// hookNet runs a function before a step reaches the cluster of the test.
type hookNet struct {
	closureNet
	before func(ctx context.Context, g closureGroup, req clonesnap.StepRequest) error
}

func (h *hookNet) Step(ctx context.Context, g closureGroup, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	if h.before != nil {
		if err := h.before(ctx, g, req); err != nil {
			return clonesnap.StepResult{}, err
		}
	}
	return h.closureNet.Step(ctx, g, req)
}

// takeSnapshot makes a snapshot of shop by the task and returns its id and private name.
func (c *snapCluster) takeSnapshot(nonce string) (int64, string) {
	c.t.Helper()
	id := c.nextID()
	in := c.input(id, nonce)
	if tk := c.create(in); tk.State != task.Done {
		c.t.Fatalf("the snapshot: %s %+v", tk.State, tk.Error)
	}
	return id, snapshotName(id, nonce)
}

// goBack asks for the going back like the HTTP layer does and waits for the task.
func (c *snapCluster) goBack(id int64, method string) (task.Task, error) {
	c.t.Helper()
	tk, err := c.o.RevertDatabaseToSnapshot(context.Background(), clonesnap.GoBackRequest{Database: "shop", Snapshot: id, Method: method, Confirm: "shop"}, "su2")
	if err != nil {
		return task.Task{}, err
	}
	got := c.wait(tk.ID)
	// The task is recorded as failed before its OnFail hook runs: the run is over when the goroutine of the task has ended.
	c.o.wg.Wait()
	return got, nil
}

// count is the number of rows of items in the database db of the instance, as the service role.
func (c *snapCluster) count(inst int, db string) int {
	c.t.Helper()
	d := c.in[inst].Connect(c.t, db)
	defer func() { _ = d.Close(context.Background()) }()
	var n int
	if err := d.QueryRow(context.Background(), `SELECT count(*) FROM items`).Scan(&n); err != nil {
		c.t.Fatalf("instance %d, database %s: %v", inst, db, err)
	}
	return n
}

// peek counts the rows of items in a hidden database: it lets connections in for the time of the read, as the test's own superuser.
func (c *snapCluster) peek(inst int, db string) (n int, hasExtra bool) {
	c.t.Helper()
	pc := c.in[inst].Connect(c.t, "postgres")
	exec1(c.t, pc, `ALTER DATABASE `+db+` ALLOW_CONNECTIONS true`)
	defer exec1(c.t, pc, `ALTER DATABASE `+db+` ALLOW_CONNECTIONS false`)
	d, err := pgx.Connect(context.Background(), c.in[inst].DSN(db))
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = d.Close(context.Background()) }()
	if err := d.QueryRow(context.Background(), `SELECT count(*) FROM items`).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	_ = d.QueryRow(context.Background(), `SELECT to_regclass('extra') IS NOT NULL`).Scan(&hasExtra)
	return n, hasExtra
}

type dbProps struct {
	Owner   string
	Limit   int
	Comment string
	ACL     string
	Setting string
	Role    string
	Oid     uint32
}

func (c *snapCluster) props(inst int, db string) dbProps {
	c.t.Helper()
	var p dbProps
	var comment *string
	pc := c.in[inst].Connect(c.t, "postgres")
	if err := pc.QueryRow(context.Background(), `SELECT pg_get_userbyid(d.datdba), d.datconnlimit, shobj_description(d.oid, 'pg_database'),
			coalesce((SELECT string_agg(x::text, ',' ORDER BY x::text) FROM unnest(d.datacl) x), ''),
			coalesce((SELECT string_agg(c, ',' ORDER BY c) FROM pg_db_role_setting s, unnest(s.setconfig) c WHERE s.setdatabase = d.oid AND s.setrole = 0), ''),
			coalesce((SELECT string_agg(c, ',' ORDER BY c) FROM pg_db_role_setting s, unnest(s.setconfig) c WHERE s.setdatabase = d.oid AND s.setrole <> 0), ''), d.oid
		FROM pg_database d WHERE d.datname = $1`, db).Scan(&p.Owner, &p.Limit, &comment, &p.ACL, &p.Setting, &p.Role, &p.Oid); err != nil {
		c.t.Fatalf("instance %d, database %s: %v", inst, db, err)
	}
	if comment != nil {
		p.Comment = *comment
	}
	return p
}

// changeShop makes the live database differ from what a snapshot holds: more rows, a table, another owner, an explicit ACL, a setting of the database and of a role in it.
func (c *snapCluster) changeShop() {
	c.t.Helper()
	for id, in := range c.in {
		d := in.Connect(c.t, "shop")
		exec1(c.t, d, `INSERT INTO items SELECT g, 'later' FROM generate_series(100000, 100049) g`)
		exec1(c.t, d, `CREATE TABLE extra (id int)`)
		_ = d.Close(context.Background())
		pc := in.Connect(c.t, "postgres")
		exec1(c.t, pc, `ALTER DATABASE shop OWNER TO app`)
		exec1(c.t, pc, `REVOKE CONNECT ON DATABASE shop FROM PUBLIC`)
		exec1(c.t, pc, `GRANT CONNECT ON DATABASE shop TO app, su2`)
		exec1(c.t, pc, `ALTER DATABASE shop SET work_mem = '7MB'`)
		exec1(c.t, pc, `ALTER ROLE app IN DATABASE shop SET statement_timeout = '5s'`)
		_ = id
	}
}

func (c *snapCluster) rowOf(id int64) (kind, state string, expires *time.Time, ok bool) {
	sys := c.in[11].Connect(c.t, sysdb.Database)
	if err := sys.QueryRow(context.Background(), `SELECT kind, state, expires_at FROM kingres_cp.db_snapshot WHERE id = $1`, id).Scan(&kind, &state, &expires); err != nil {
		return "", "", nil, false
	}
	return kind, state, expires, true
}

// beforeOf finds the snapshot of kind beforeGoBack that the task made (the newest one), with its private name.
func (c *snapCluster) beforeOf() (id int64, phys string) {
	c.t.Helper()
	sys := c.in[11].Connect(c.t, sysdb.Database)
	if err := sys.QueryRow(context.Background(), `SELECT id, physical_name FROM kingres_cp.db_snapshot WHERE kind = 'beforeGoBack' ORDER BY id DESC LIMIT 1`).Scan(&id, &phys); err != nil {
		c.t.Fatalf("no snapshot of kind beforeGoBack: %v", err)
	}
	return id, phys
}

func (c *snapCluster) requireNoClones(why string) {
	c.t.Helper()
	for id, in := range c.in {
		rows, err := in.Connect(c.t, "postgres").Query(context.Background(), `SELECT datname FROM pg_database WHERE datname LIKE 'kingres\_clone\_%'`)
		if err != nil {
			c.t.Fatal(err)
		}
		var left []string
		for rows.Next() {
			var n string
			_ = rows.Scan(&n)
			left = append(left, n)
		}
		rows.Close()
		if len(left) > 0 {
			c.t.Errorf("%s: instance %d still has the private copies %v", why, id, left)
		}
	}
}

// Method swap: the chosen snapshot becomes the live database and is consumed, the old live database is kept as a snapshot of kind beforeGoBack with no expiry, and the
// properties follow the name (owner, ACL, settings of the database and of a role, limit, comment); going back to the kept state undoes it (13.4, T12).
func TestIntegrationGoBackSwap(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	snap, snapName := c.takeSnapshot("0123456789ab")
	c.changeShop()
	was := map[int]dbProps{}
	for inst := range c.in {
		was[inst] = c.props(inst, "shop")
		if was[inst].Owner != "app" || was[inst].Limit != 20 || was[inst].Comment != "my shop" || was[inst].Setting != "work_mem=7MB" || !strings.Contains(was[inst].Role, "statement_timeout=5s") {
			t.Fatalf("the test's own setup: %+v", was[inst])
		}
	}
	snapOid := map[int]uint32{}
	for inst := range c.in {
		snapOid[inst] = c.props(inst, snapName).Oid
	}

	// The refusals that come before anything is closed.
	o := c.o
	if _, err := o.RevertDatabaseToSnapshot(ctx, clonesnap.GoBackRequest{Database: "shop", Snapshot: snap, Confirm: "shop"}, "su2"); problemCode(err) != problem.ValidationFailed {
		t.Errorf("a request without a method: %v", err)
	}
	if _, err := o.RevertDatabaseToSnapshot(ctx, clonesnap.GoBackRequest{Database: "shop", Snapshot: snap, Method: "swapp", Confirm: "shop"}, "su2"); problemCode(err) != problem.ValidationFailed {
		t.Errorf("an unknown method: %v", err)
	}
	if _, err := o.RevertDatabaseToSnapshot(ctx, clonesnap.GoBackRequest{Database: "shop", Snapshot: snap, Method: "swap", Confirm: "shopp"}, "su2"); problemCode(err) != problem.ValidationFailed {
		t.Errorf("a confirmation that is not the name: %v", err)
	}
	if _, err := o.RevertDatabaseToSnapshot(ctx, clonesnap.GoBackRequest{Database: "shop", Snapshot: snap, Method: "swap", Confirm: "shop"}, "nobody"); problemCode(err) != problem.Forbidden {
		t.Errorf("a role that cannot act as the owner: %v", err)
	}
	if _, err := o.RevertDatabaseToSnapshot(ctx, clonesnap.GoBackRequest{Database: "shop", Snapshot: snap + 100, Method: "swap", Confirm: "shop"}, "su2"); problemCode(err) != problem.NotFound {
		t.Errorf("a snapshot that is not there: %v", err)
	}
	if _, err := o.RevertDatabaseToSnapshot(ctx, clonesnap.GoBackRequest{Database: "nothere", Snapshot: snap, Method: "swap", Confirm: "nothere"}, "su2"); problemCode(err) != problem.NotFound {
		t.Errorf("a database that is not there: %v", err)
	}
	c.requireOpen("after the refusals")

	tk, err := c.goBack(snap, "swap")
	if err != nil || tk.State != task.Done {
		t.Fatalf("going back by swap: %v %+v %+v", err, tk.State, tk.Error)
	}
	before, beforeName := c.beforeOf()
	for inst, in := range c.in {
		if n := c.count(inst, "shop"); n != 100*inst {
			t.Errorf("instance %d: shop has %d rows, the snapshot had %d", inst, n, 100*inst)
		}
		d := in.Connect(t, "shop")
		var extra bool
		_ = d.QueryRow(ctx, `SELECT to_regclass('extra') IS NOT NULL`).Scan(&extra)
		_ = d.Close(ctx)
		if extra {
			t.Errorf("instance %d: a table made after the snapshot is still there", inst)
		}
		now := c.props(inst, "shop")
		if now.Oid != snapOid[inst] {
			t.Errorf("instance %d: shop is not the snapshot itself (nothing is copied by swap)", inst)
		}
		if now.Owner != was[inst].Owner || now.Limit != was[inst].Limit || now.Comment != was[inst].Comment || now.ACL != was[inst].ACL || now.Setting != was[inst].Setting || now.Role != was[inst].Role {
			t.Errorf("instance %d: the properties did not follow the name:\n now %+v\n was %+v", inst, now, was[inst])
		}
		// The old live database is the kept state: hidden, marked, owned by the service role, with the writes made since the snapshot.
		kept := c.props(inst, beforeName)
		var allow bool
		var me string
		pc := in.Connect(t, "postgres")
		_ = pc.QueryRow(ctx, `SELECT datallowconn, current_user FROM pg_database WHERE datname = $1`, beforeName).Scan(&allow, &me)
		if allow || kept.Owner != me || kept.Comment != importdb.Marker(beforeName) || kept.Oid != was[inst].Oid {
			t.Errorf("instance %d: the kept state %+v (allowconn %v, service role %s)", inst, kept, allow, me)
		}
		if n, extra := c.peek(inst, beforeName); n != 100*inst+50 || !extra {
			t.Errorf("instance %d: the kept state holds %d rows, extra table %v", inst, n, extra)
		}
		if names, err := importdb.List(ctx, pc); err != nil {
			t.Fatal(err)
		} else {
			for _, n := range names {
				if n == beforeName || n == snapName {
					t.Errorf("instance %d: the walk lists %s", inst, n)
				}
			}
		}
		if a, err := appConn(ctx, in, "shop"); err != nil {
			t.Errorf("instance %d: the owner cannot connect after going back: %v", inst, err)
		} else {
			_ = a.Close(ctx)
		}
	}
	// The rows: the chosen snapshot is consumed, the kept state is ready with no expiry and the topology and the sizes of the old live database.
	if _, _, _, ok := c.rowOf(snap); ok {
		t.Error("the snapshot that went live is still a snapshot")
	}
	if kind, state, exp, ok := c.rowOf(before); !ok || kind != "beforeGoBack" || state != "ready" || exp != nil {
		t.Errorf("the kept state: %q %q %v %v", kind, state, exp, ok)
	}
	list, err := o.ListDatabaseSnapshots(ctx, "shop")
	if err != nil || len(list.Items) != 1 || list.Items[0].ID != before || !list.Items[0].CanGoBack || list.Items[0].TotalBytes <= 0 || !strings.HasPrefix(list.Items[0].Label, "before going back") {
		t.Fatalf("the list after going back: %+v %v", list, err)
	}
	if rec, err := o.readClosure(ctx, "shop"); err != nil || rec != nil {
		t.Errorf("the closure record is left: %+v %v", rec, err)
	}
	c.requireNoClones("after a swap")

	// Going back to the kept state undoes it: the writes are back, and the state before the undo is kept in its turn.
	tk, err = c.goBack(before, "swap")
	if err != nil || tk.State != task.Done {
		t.Fatalf("the undo: %v %+v %+v", err, tk.State, tk.Error)
	}
	for inst := range c.in {
		if n := c.count(inst, "shop"); n != 100*inst+50 {
			t.Errorf("instance %d: after the undo shop has %d rows", inst, n)
		}
		if p := c.props(inst, "shop"); p.Oid != was[inst].Oid || p.Owner != "app" || p.ACL != was[inst].ACL {
			t.Errorf("instance %d: after the undo: %+v", inst, p)
		}
	}
	if _, _, _, ok := c.rowOf(before); ok {
		t.Error("the kept state that went live is still a snapshot")
	}
	if l, err := o.ListDatabaseSnapshots(ctx, "shop"); err != nil || len(l.Items) != 1 || l.Items[0].Kind != "beforeGoBack" {
		t.Errorf("after the undo: %+v %v", l.Items, err)
	}
	c.requireOpen("after the undo")
}

// Method copy: a copy of the snapshot is made while the live database is closed and takes the name; the snapshot stays ready, the count grows by one, and the count limit
// refuses this method and not swap (T30, T25).
func TestIntegrationGoBackCopy(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	snap, snapName := c.takeSnapshot("0123456789ab")
	c.changeShop()
	was := map[int]dbProps{}
	for inst := range c.in {
		was[inst] = c.props(inst, "shop")
	}
	var closedCopy atomic.Bool
	var copyAt, swapAt atomic.Int64
	c.o.closureNetOverride = &hookNet{closureNet: c.closureCluster, before: func(ctx context.Context, g closureGroup, req clonesnap.StepRequest) error {
		switch {
		case req.Kind == clonesnap.StepCopy && req.Params.FromSnapshot:
			// The copy is made under the closure: the live database carries the stamp and nobody but the service role is in it.
			inst := c.in[g.Instance]
			pc := inst.Connect(t, "postgres")
			var lim int
			var comment *string
			_ = pc.QueryRow(ctx, `SELECT datconnlimit, shobj_description(oid, 'pg_database') FROM pg_database WHERE datname = 'shop'`).Scan(&lim, &comment)
			closedCopy.Store(lim == 0 && comment != nil && strings.HasPrefix(*comment, clonesnap.StampPrefix))
			copyAt.Store(time.Now().UnixNano())
		case req.Kind == clonesnap.StepSwap:
			swapAt.CompareAndSwap(0, time.Now().UnixNano())
		}
		return nil
	}}
	tk, err := c.goBack(snap, "copy")
	if err != nil || tk.State != task.Done {
		t.Fatalf("going back by copy: %v %+v %+v", err, tk.State, tk.Error)
	}
	if !closedCopy.Load() || copyAt.Load() == 0 || swapAt.Load() < copyAt.Load() {
		t.Errorf("the copy was not made under the closure before the swap: closed %v copy %d swap %d", closedCopy.Load(), copyAt.Load(), swapAt.Load())
	}
	before, beforeName := c.beforeOf()
	for inst := range c.in {
		if n := c.count(inst, "shop"); n != 100*inst {
			t.Errorf("instance %d: shop has %d rows", inst, n)
		}
		now := c.props(inst, "shop")
		if now.Oid == c.props(inst, snapName).Oid || now.Oid == was[inst].Oid {
			t.Errorf("instance %d: the live database must be a copy, not the snapshot nor the old database", inst)
		}
		if now.Owner != "app" || now.ACL != was[inst].ACL || now.Setting != was[inst].Setting || now.Limit != 20 || now.Comment != "my shop" {
			t.Errorf("instance %d: properties %+v want %+v", inst, now, was[inst])
		}
		if n, _ := c.peek(inst, snapName); n != 100*inst {
			t.Errorf("instance %d: the snapshot changed: %d rows", inst, n)
		}
		if n, extra := c.peek(inst, beforeName); n != 100*inst+50 || !extra {
			t.Errorf("instance %d: the kept state holds %d rows, extra %v", inst, n, extra)
		}
	}
	c.requireNoClones("after a copy")
	if _, state, _, ok := c.rowOf(snap); !ok || state != "ready" {
		t.Errorf("the snapshot after a copy: %q %v", state, ok)
	}
	list, _ := o.ListDatabaseSnapshots(ctx, "shop")
	if len(list.Items) != 2 || list.Limits.Count != 2 {
		t.Errorf("the count grows by one: %+v", list.Limits)
	}
	// The chosen snapshot can be used again.
	if tk, err := c.goBack(snap, "copy"); err != nil || tk.State != task.Done {
		t.Fatalf("a second going back by copy: %v %+v %+v", err, tk.State, tk.Error)
	}
	_ = before

	// The count limit refuses copy and copyOpen and not swap (12.4, 13.2).
	if _, _, err := o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{DatabaseSnapshots: &clonesnap.DatabaseSnapshotsUpdate{MaxPerDatabase: intp(3)}}); err != nil {
		t.Fatal(err)
	}
	c.o.closureNetOverride = c.closureCluster
	for _, m := range []string{"copy", "copyOpen"} {
		if _, err := c.goBack(snap, m); problemCode(err) != problem.SnapshotLimit {
			t.Errorf("method %s with the count at the limit: %v", m, err)
		}
	}
	c.requireNoClones("after the refusals")
	plan, err := o.DatabaseSnapshotGoBackPlan(ctx, "shop", snap)
	if err != nil {
		t.Fatal(err)
	}
	avail := map[string]bool{}
	for _, m := range plan.Methods {
		avail[m.Method] = m.Available
		if m.Text == "" {
			t.Errorf("method %s has no text", m.Method)
		}
	}
	if !avail["swap"] || avail["copy"] || avail["copyOpen"] || len(plan.Methods) != 3 || plan.KeptAs.ExpiresAt != nil || len(plan.Lost) == 0 {
		t.Errorf("the plan: %+v", plan.Methods)
	}
	if tk, err := c.goBack(snap, "swap"); err != nil || tk.State != task.Done {
		t.Fatalf("swap is not blocked by the count: %v %+v", err, tk.State)
	}
}

// Method copyOpen: the copy is made before the closure while the live database keeps serving; what is written during the copy is in the kept state and not in the live
// database; the closure is for the swap only (T32).
func TestIntegrationGoBackCopyOpen(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	snap, _ := c.takeSnapshot("0123456789ab")
	c.changeShop()
	var openDuringCopy atomic.Bool
	var wrote sync.Once
	c.o.closureNetOverride = &hookNet{closureNet: c.closureCluster, before: func(ctx context.Context, g closureGroup, req clonesnap.StepRequest) error {
		if req.Kind == clonesnap.StepCopy && req.Params.FromSnapshot {
			wrote.Do(func() {
				// The database is open and takes a write while the copy runs.
				d, err := pgx.Connect(ctx, c.in[11].DSN("shop"))
				if err != nil {
					return
				}
				defer func() { _ = d.Close(ctx) }()
				if _, err := d.Exec(ctx, `INSERT INTO items VALUES (777777, 'during the copy')`); err == nil {
					openDuringCopy.Store(true)
				}
			})
		}
		return nil
	}}
	tk, err := c.goBack(snap, "copyOpen")
	if err != nil || tk.State != task.Done {
		t.Fatalf("going back by copyOpen: %v %+v %+v", err, tk.State, tk.Error)
	}
	if !openDuringCopy.Load() {
		t.Error("the database was not open during the copy")
	}
	_, beforeName := c.beforeOf()
	d := c.in[11].Connect(t, "shop")
	var n int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM items WHERE id = 777777`).Scan(&n)
	if n != 0 {
		t.Error("a write made during the copy is in the live database")
	}
	if got, _ := c.peek(11, beforeName); got != 1100+50+1 {
		t.Errorf("the write made during the copy is not in the kept state: %d rows", got)
	}
	for inst := range c.in {
		if got := c.count(inst, "shop"); got != 100*inst {
			t.Errorf("instance %d: %d rows", inst, got)
		}
	}
	c.requireNoClones("after copyOpen")
	if _, state, _, ok := c.rowOf(snap); !ok || state != "ready" {
		t.Errorf("the snapshot after copyOpen: %q %v", state, ok)
	}

	// copyOpen is refused when anything uses the strictest write confirmation: by the registry, by an instance and by a setting of a database or a role (13.1); the other two
	// methods stay available.
	sys := c.in[11].Connect(t, sysdb.Database)
	exec1(t, sys, `INSERT INTO kingres_cp.database_setting (database_name, sharding_enabled, durability, ledger_mode, created_by) VALUES ('other', false, 'syncApply', 'off', 'admin')`)
	if _, err := c.goBack(snap, "copyOpen"); problemCode(err) != problem.SyncApplyInUse || !strings.Contains(err.Error(), "other") {
		t.Errorf("copyOpen with a database on syncApply: %v", err)
	}
	exec1(t, sys, `DELETE FROM kingres_cp.database_setting WHERE database_name = 'other'`)
	prev := c.o.storageReportOverride
	c.o.storageReportOverride = func(ctx context.Context, db string) ([]clonesnap.InstanceStorage, error) {
		r, err := prev(ctx, db)
		if len(r) > 0 {
			r[0].RemoteApply = []string{"role app in database shop"}
		}
		return r, err
	}
	if _, err := c.goBack(snap, "copyOpen"); problemCode(err) != problem.SyncApplyInUse || !strings.Contains(err.Error(), "role app in database shop") {
		t.Errorf("copyOpen with a setting that gives remote_apply: %v", err)
	}
	plan, err := c.o.DatabaseSnapshotGoBackPlan(ctx, "shop", snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range plan.Methods {
		if want := m.Method != "copyOpen"; m.Available != want {
			t.Errorf("method %s available %v: %+v", m.Method, m.Available, m.Refusals)
		}
	}
	c.o.storageReportOverride = prev
	for _, m := range []string{"copy", "swap"} {
		if tk, err := c.goBack(snap, m); err != nil || tk.State != task.Done {
			t.Errorf("method %s with syncApply in use: %v %+v", m, err, tk.State)
		}
	}
}

// A cancel during the open copy removes the copies on every group, closes nothing and leaves no row of the kept state (T32).
func TestIntegrationGoBackCopyOpenCancel(t *testing.T) {
	c := newSnapCluster(t)
	snap, _ := c.takeSnapshot("0123456789ab")
	started := make(chan struct{})
	var once sync.Once
	c.o.closureNetOverride = &hookNet{closureNet: c.closureCluster, before: func(ctx context.Context, g closureGroup, req clonesnap.StepRequest) error {
		if req.Kind == clonesnap.StepCopy && req.Params.FromSnapshot {
			once.Do(func() { close(started) })
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	tk, err := c.o.RevertDatabaseToSnapshot(context.Background(), clonesnap.GoBackRequest{Database: "shop", Snapshot: snap, Method: "copyOpen", Confirm: "shop"}, "su2")
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := c.eng.Cancel(context.Background(), tk.ID); err != nil {
		t.Fatal(err)
	}
	got := c.wait(tk.ID)
	c.o.wg.Wait()
	if got.State != task.Failed {
		t.Fatalf("a canceled going back: %s %+v", got.State, got.Error)
	}
	c.requireOpen("after the cancel")
	c.requireNoClones("after the cancel")
	sys := c.in[11].Connect(t, sysdb.Database)
	var n int
	_ = sys.QueryRow(context.Background(), `SELECT count(*) FROM kingres_cp.db_snapshot WHERE kind = 'beforeGoBack'`).Scan(&n)
	if n != 0 {
		t.Errorf("a canceled going back left %d rows of the kept state", n)
	}
	if c.count(11, "shop") != 1100 {
		t.Error("the live database was touched")
	}
}

// The checks of 13.2 that read the live database and the cluster: a topology that changed, a changed setting or extension, the ledger extension, a logical slot (which
// the request may acknowledge), a closure, and a snapshot that is not ready (T12).
func TestIntegrationGoBackRefusals(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	snap, snapName := c.takeSnapshot("0123456789ab")
	req := clonesnap.GoBackRequest{Database: "shop", Snapshot: snap, Method: "swap", Confirm: "shop"}
	expect := func(why string, want problem.Code) {
		t.Helper()
		if _, err := o.RevertDatabaseToSnapshot(ctx, req, "su2"); problemCode(err) != want {
			t.Errorf("%s: %v", why, err)
		}
		c.requireOpen(why)
	}
	// A failover since: the stored fingerprint differs from the live one.
	c.setFP(func(f *clonesnap.Fingerprint) { f.Term++ })
	expect("a change of the catalog term", problem.TopologyChanged)
	c.setFP(func(f *clonesnap.Fingerprint) { f.Term-- })
	// The map version is not compared (C-k).
	c.setFP(func(f *clonesnap.Fingerprint) { f.MapVersion += 5 })
	plan, err := o.DatabaseSnapshotGoBackPlan(ctx, "shop", snap)
	if err != nil || firstFailed(plan.Checks) != nil {
		t.Errorf("a changed map version stops a going back: %+v %v", plan.Checks, err)
	}
	c.setFP(func(f *clonesnap.Fingerprint) { f.MapVersion -= 5 })

	// A setting of the registry that only ever changes one way.
	sys := c.in[11].Connect(t, sysdb.Database)
	exec1(t, sys, `UPDATE kingres_cp.database_setting SET ledger_mode = 'optIn' WHERE database_name = 'shop'`)
	expect("a changed ledger mode", problem.SettingsChanged)
	exec1(t, sys, `UPDATE kingres_cp.database_setting SET ledger_mode = 'off' WHERE database_name = 'shop'`)

	// A logical slot that ties the live database on a primary: refused, and accepted when the request says it is left.
	exec1(t, c.in[11].Connect(t, "shop"), `SELECT pg_create_logical_replication_slot('keep_me', 'pgoutput')`)
	expect("a logical slot", problem.LogicalSlotsPresent)
	req.Acknowledge = []string{clonesnap.AckLogicalSlotsLeft}
	if _, err := o.RevertDatabaseToSnapshot(ctx, clonesnap.GoBackRequest{Database: "shop", Snapshot: snap, Method: "swap", Confirm: "shop", Acknowledge: []string{"bogus"}}, "su2"); problemCode(err) != problem.ValidationFailed {
		t.Errorf("an unknown acknowledgement: %v", err)
	}
	row, _ := o.goBackRowOf(ctx, "shop", snap)
	checks, _, _, err := o.goBackBase(ctx, "shop", row, req.Acknowledge)
	if err != nil || firstFailed(checks) != nil {
		t.Errorf("an acknowledged slot: %+v %v", checks, err)
	}
	exec1(t, c.in[11].Connect(t, "shop"), `SELECT pg_drop_replication_slot('keep_me')`)
	req.Acknowledge = nil

	// The ledger extension in the snapshot (or in the live database) refuses a going back (7.4, C-c).
	exec1(t, c.in[11].Connect(t, sysdb.Database), `UPDATE kingres_cp.db_snapshot SET settings = pg_catalog.jsonb_set(settings, '{extensions,kingres_ledger}', '"0.3"') WHERE id = $1`, snap)
	ledgerRow, _ := o.goBackRowOf(ctx, "shop", snap)
	ledgerChecks, _, _, _ := o.goBackBase(ctx, "shop", ledgerRow, nil)
	ledgerFailed := false
	for _, ck := range ledgerChecks {
		ledgerFailed = ledgerFailed || (ck.Code == "ledger_in_use" && !ck.OK)
	}
	if !ledgerFailed {
		t.Errorf("the ledger extension in the snapshot is not refused: %+v", ledgerChecks)
	}
	exec1(t, c.in[11].Connect(t, sysdb.Database), `UPDATE kingres_cp.db_snapshot SET settings = settings #- '{extensions,kingres_ledger}' WHERE id = $1`, snap)
	// A closed database (a closure record) and a snapshot that is not ready.
	if ok, err := o.writeClosure(ctx, closureRecord{Database: "shop", Task: 99, Reason: clonesnap.ReasonClone, Nonce: "ffffffffffff", DeadlineAt: time.Now().Add(time.Hour), FP: clonesnap.Fingerprint{Term: 4}}); err != nil || !ok {
		t.Fatalf("the record: %v %v", ok, err)
	}
	if _, err := o.RevertDatabaseToSnapshot(ctx, req, "su2"); problemCode(err) != problem.DatabaseClosed {
		t.Errorf("a closed database: %v", err)
	}
	if err := o.deleteClosure(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	exec1(t, c.in[11].Connect(t, sysdb.Database), `UPDATE kingres_cp.db_snapshot SET state = 'deleting' WHERE id = $1`, snap)
	expect("a snapshot that is not ready", problem.SnapshotNotReady)
	exec1(t, c.in[11].Connect(t, sysdb.Database), `UPDATE kingres_cp.db_snapshot SET state = 'ready' WHERE id = $1`, snap)
	// A snapshot database that is missing on one group.
	exec1(t, c.in[12].Connect(t, "postgres"), `DROP DATABASE `+snapName)
	expect("a snapshot that is missing on a group", problem.SnapshotNotReady)
}

// Faults: a failure at each step before the commit mark puts the names back on every group, reopens the live database as it was, removes the copy and the row of the kept
// state, and leaves the snapshot ready; a failure after the mark only goes forward (T13, T28).
func TestIntegrationGoBackFaults(t *testing.T) {
	for _, method := range []string{"swap", "copy"} {
		for _, kind := range []string{clonesnap.StepSwap, clonesnap.StepProps, clonesnap.StepEndReaders} {
			t.Run(method+"/"+kind, func(t *testing.T) {
				c := newSnapCluster(t)
				snap, snapName := c.takeSnapshot("0123456789ab")
				c.changeShop()
				was := map[int]dbProps{}
				for inst := range c.in {
					was[inst] = c.props(inst, "shop")
				}
				fn := &failNet{closureNet: c.closureCluster}
				c.o.closureNetOverride = fn
				fn.set(kind, 2)
				tk, err := c.goBack(snap, method)
				if err != nil || tk.State != task.Failed {
					t.Fatalf("a failure of %s on group 2: %v %s %+v", kind, err, tk.State, tk.Error)
				}
				if !strings.Contains(tk.Error.Message, "the swap was reverted") && kind != clonesnap.StepSwap {
					t.Errorf("the note: %q", tk.Error.Message)
				}
				for inst := range c.in {
					now := c.props(inst, "shop")
					if now.Oid != was[inst].Oid || now.Owner != "app" || now.Limit != 20 || now.Comment != "my shop" || now.ACL != was[inst].ACL || now.Setting != was[inst].Setting || now.Role != was[inst].Role {
						t.Errorf("instance %d: shop is not as it was: %+v want %+v", inst, now, was[inst])
					}
					if n := c.count(inst, "shop"); n != 100*inst+50 {
						t.Errorf("instance %d: %d rows", inst, n)
					}
					if n, _ := c.peek(inst, snapName); n != 100*inst {
						t.Errorf("instance %d: the snapshot changed: %d rows", inst, n)
					}
				}
				c.requireNoClones("after the failure")
				if _, state, _, ok := c.rowOf(snap); !ok || state != "ready" {
					t.Errorf("the snapshot after the failure: %q %v", state, ok)
				}
				sys := c.in[11].Connect(t, sysdb.Database)
				var n int
				_ = sys.QueryRow(context.Background(), `SELECT count(*) FROM kingres_cp.db_snapshot WHERE kind = 'beforeGoBack'`).Scan(&n)
				if n != 0 {
					t.Errorf("a failed going back left %d rows of the kept state", n)
				}
				if names := c.snapNames(11); len(names) != 1 || names[0] != snapName {
					t.Errorf("the snapshot databases after the failure: %v", names)
				}
				if rec, err := c.o.readClosure(context.Background(), "shop"); err != nil || rec != nil {
					t.Errorf("the closure record is left: %+v %v", rec, err)
				}
				// The same request goes through afterwards (the failure was retryable and left nothing behind).
				fn.set("", 0)
				if tk, err := c.goBack(snap, method); err != nil || tk.State != task.Done {
					t.Fatalf("the retry: %v %+v %+v", err, tk.State, tk.Error)
				}
			})
		}
	}
}

// After the commit mark a failure is not undone: the roll forward tries again until the database is open (13.3 step 11, R9).
func TestIntegrationGoBackRollsForwardAfterTheMark(t *testing.T) {
	c := newSnapCluster(t)
	oldF, oldP, oldC := importForwardPause, otherErrorPause, importCommitPause
	importForwardPause, otherErrorPause, importCommitPause = time.Millisecond, time.Millisecond, time.Millisecond
	t.Cleanup(func() { importForwardPause, otherErrorPause, importCommitPause = oldF, oldP, oldC })
	snap, _ := c.takeSnapshot("0123456789ab")
	c.changeShop()
	var fails atomic.Int32
	c.o.closureNetOverride = &hookNet{closureNet: c.closureCluster, before: func(ctx context.Context, g closureGroup, req clonesnap.StepRequest) error {
		if req.Kind == clonesnap.StepOpen && fails.Add(1) <= 2 {
			return errors.New("the server does not answer")
		}
		return nil
	}}
	tk, err := c.goBack(snap, "swap")
	if err != nil || tk.State != task.Done {
		t.Fatalf("going back with two failures after the mark: %v %s %+v", err, tk.State, tk.Error)
	}
	if fails.Load() < 3 {
		t.Errorf("the opening was not tried again: %d", fails.Load())
	}
	for inst := range c.in {
		if n := c.count(inst, "shop"); n != 100*inst {
			t.Errorf("instance %d: %d rows", inst, n)
		}
	}
	if _, state, _, ok := c.rowOf(snap); ok {
		t.Errorf("the consumed snapshot is left: %q", state)
	}
	if rec, _ := c.o.readClosure(context.Background(), "shop"); rec != nil {
		t.Error("the closure record is left")
	}
}

// The kinds of the call on one instance: the swap is one transaction and is refused for names that are not private ones, a database that is not closed by this closure, and a
// kept name that exists; the swap that was made is read as done; the reversal puts everything back; the copy of a snapshot refuses any other template (T12, T30).
func TestIntegrationSwapKind(t *testing.T) {
	o, in := pgOps(t)
	opsOn(o, map[int]*pgtest.Instance{11: in})
	prepareShop(t, in)
	ctx := context.Background()
	const nonce = "0123456789ab"
	pc := in.Connect(t, "postgres")
	exec1(t, pc, `CREATE DATABASE kingres_snap_5_`+nonce)
	exec1(t, pc, `COMMENT ON DATABASE kingres_snap_5_`+nonce+` IS '`+importdb.Marker("kingres_snap_5_"+nonce)+`'`)
	exec1(t, pc, `ALTER DATABASE kingres_snap_5_`+nonce+` ALLOW_CONNECTIONS false`)
	var me string
	_ = pc.QueryRow(ctx, `SELECT current_user`).Scan(&me)
	lim := 20
	p := clonesnap.StepParams{Task: 9, Nonce: nonce, OrigLimit: &lim, Incoming: "kingres_snap_5_" + nonce, Before: "kingres_snap_6_" + nonce, Direction: clonesnap.SwapForward, Props: &clonesnap.Props{Owner: me}}
	call := func(db string, p clonesnap.StepParams) (clonesnap.StepResult, error) {
		return o.CloneStepLocal(ctx, clonesnap.StepRequest{Kind: clonesnap.StepSwap, Instance: 11, Database: db, Params: p})
	}
	// Not closed by this closure: refused, nothing changes.
	if _, err := call("shop", p); err == nil || !strings.Contains(err.Error(), "not closed by this closure") {
		t.Fatalf("a swap of a database that is not closed: %v", err)
	}
	// Names: a live name with a private prefix, a kept name that is not a snapshot's, a wrong direction, a missing closure.
	bad := []struct {
		db string
		f  func(p clonesnap.StepParams) clonesnap.StepParams
	}{
		{"kingres_clone_1_" + nonce, func(p clonesnap.StepParams) clonesnap.StepParams { return p }},
		{"postgres", func(p clonesnap.StepParams) clonesnap.StepParams { return p }},
		{"shop", func(p clonesnap.StepParams) clonesnap.StepParams { p.Before = "shop_before"; return p }},
		{"shop", func(p clonesnap.StepParams) clonesnap.StepParams { p.Incoming = "other"; return p }},
		{"shop", func(p clonesnap.StepParams) clonesnap.StepParams { p.Direction = "sideways"; return p }},
		{"shop", func(p clonesnap.StepParams) clonesnap.StepParams { p.OrigLimit = nil; return p }},
		{"shop", func(p clonesnap.StepParams) clonesnap.StepParams { p.Incoming = p.Before; return p }},
	}
	for k, b := range bad {
		if _, err := call(b.db, b.f(p)); !errors.Is(err, ErrCloneStep) {
			t.Errorf("case %d must be refused as a bad request: %v", k, err)
		}
	}
	// The door: the closure of this task.
	if _, err := stepOn(o, 11, clonesnap.StepDoor, clonesnap.StepParams{Task: 9, Nonce: nonce, OrigLimit: &lim}); err != nil {
		t.Fatal(err)
	}
	// The incoming database must carry its marker.
	exec1(t, pc, `COMMENT ON DATABASE kingres_snap_5_`+nonce+` IS 'something else'`)
	if _, err := call("shop", p); err == nil || !strings.Contains(err.Error(), "incoming") {
		t.Fatalf("an incoming database without the marker: %v", err)
	}
	exec1(t, pc, `COMMENT ON DATABASE kingres_snap_5_`+nonce+` IS '`+importdb.Marker("kingres_snap_5_"+nonce)+`'`)
	// The statements are one transaction: a failure after the first rename leaves every name as it was.
	swapTxHook = func(i int) error {
		if i == 5 {
			return errors.New("the connection was lost")
		}
		return nil
	}
	if _, err := call("shop", p); err == nil || !strings.Contains(err.Error(), "the connection was lost") {
		t.Fatalf("a swap that fails in the middle: %v", err)
	}
	swapTxHook = nil
	for name, want := range map[string]bool{"shop": true, "kingres_snap_5_" + nonce: true, "kingres_snap_6_" + nonce: false} {
		var n int
		_ = pc.QueryRow(ctx, `SELECT count(*) FROM pg_database WHERE datname = $1`, name).Scan(&n)
		if (n == 1) != want {
			t.Errorf("after a swap that failed in the middle the database %s exists: %v, want %v", name, n == 1, want)
		}
	}
	var liveComment *string
	_ = pc.QueryRow(ctx, `SELECT shobj_description(oid, 'pg_database') FROM pg_database WHERE datname = 'shop'`).Scan(&liveComment)
	if liveComment == nil || *liveComment != clonesnap.FormatStamp(clonesnap.Stamp{Task: 9, Nonce: nonce, OrigLimit: 20}) {
		t.Errorf("the live database lost its stamp: %v", liveComment)
	}
	r, err := call("shop", p)
	if err != nil || !r.Renamed {
		t.Fatalf("the swap: %+v %v", r, err)
	}
	st := func(name string) (exists bool, allow bool, lim int, comment string) {
		var c *string
		err := pc.QueryRow(ctx, `SELECT datallowconn, datconnlimit, shobj_description(oid, 'pg_database') FROM pg_database WHERE datname = $1`, name).Scan(&allow, &lim, &c)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, false, 0, ""
		}
		if err != nil {
			t.Fatal(err)
		}
		if c != nil {
			comment = *c
		}
		return true, allow, lim, comment
	}
	stamp := clonesnap.FormatStamp(clonesnap.Stamp{Task: 9, Nonce: nonce, OrigLimit: 20})
	if ex, allow, l, cm := st("shop"); !ex || !allow || l != 0 || cm != stamp {
		t.Errorf("the live name after the swap: %v %v %d %q", ex, allow, l, cm)
	}
	if ex, allow, l, cm := st("kingres_snap_6_" + nonce); !ex || allow || l != 0 || cm != importdb.Marker("kingres_snap_6_"+nonce) {
		t.Errorf("the kept name after the swap: %v %v %d %q", ex, allow, l, cm)
	}
	if ex, _, _, _ := st("kingres_snap_5_" + nonce); ex {
		t.Error("the incoming name is left")
	}
	// A swap that was made is read as done.
	if r, err := call("shop", p); err != nil || r.Renamed {
		t.Errorf("the swap again: %+v %v", r, err)
	}
	// The reversal puts everything back, and a reversal that was made is done.
	p.Direction = clonesnap.SwapBack
	if r, err := call("shop", p); err != nil || !r.Renamed {
		t.Fatalf("the reversal: %+v %v", r, err)
	}
	if ex, allow, l, cm := st("kingres_snap_5_" + nonce); !ex || allow || l != 0 || cm != importdb.Marker("kingres_snap_5_"+nonce) {
		t.Errorf("the incoming name after the reversal: %v %v %d %q", ex, allow, l, cm)
	}
	if ex, _, l, cm := st("shop"); !ex || l != 0 || cm != stamp {
		t.Errorf("the live name after the reversal: %v %d %q", ex, l, cm)
	}
	if r, err := call("shop", p); err != nil || r.Renamed {
		t.Errorf("the reversal again: %+v %v", r, err)
	}

	// The copy of a snapshot: any other template is refused, and the copy is created closed.
	cp := clonesnap.StepParams{Private: "kingres_clone_7_" + nonce, Strategy: clonesnap.StrategyWalLog, FromSnapshot: true}
	if _, err := o.CloneStepLocal(ctx, clonesnap.StepRequest{Kind: clonesnap.StepCopy, Instance: 11, Database: "shop", Params: cp}); !errors.Is(err, ErrCloneStep) {
		t.Errorf("a copy of the live database as a snapshot template: %v", err)
	}
	exec1(t, pc, `CREATE DATABASE kingres_snap_8_`+nonce)
	if _, err := o.CloneStepLocal(ctx, clonesnap.StepRequest{Kind: clonesnap.StepCopy, Instance: 11, Database: "kingres_snap_8_" + nonce, Params: cp}); err == nil || !strings.Contains(err.Error(), "not a snapshot of this cluster") {
		t.Errorf("a snapshot without its marker: %v", err)
	}
	if _, err := o.CloneStepLocal(ctx, clonesnap.StepRequest{Kind: clonesnap.StepCopy, Instance: 11, Database: "kingres_snap_5_" + nonce, Params: cp}); err != nil {
		t.Fatalf("the copy of a snapshot: %v", err)
	}
	if ex, allow, l, cm := st("kingres_clone_7_" + nonce); !ex || allow || l != 0 || cm != importdb.Marker("kingres_clone_7_"+nonce) {
		t.Errorf("the copy: %v %v %d %q", ex, allow, l, cm)
	}

	// endstandby acts on a standby only.
	if _, err := o.CloneStepLocal(ctx, clonesnap.StepRequest{Kind: clonesnap.StepEndReaders, Instance: 11, Database: "kingres_snap_6_" + nonce, Params: clonesnap.StepParams{ReaderOid: 12345}}); !errors.Is(err, ErrNotStandby) {
		t.Errorf("endstandby on a primary: %v", err)
	}
	if _, err := o.CloneStepLocal(ctx, clonesnap.StepRequest{Kind: clonesnap.StepEndReaders, Instance: 11, Database: "kingres_snap_6_" + nonce}); !errors.Is(err, ErrCloneStep) {
		t.Errorf("endstandby with no oid: %v", err)
	}
}
