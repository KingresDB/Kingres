// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The snapshots of a database on two groups (two instances behind one Ops), against real instances of PostgreSQL 18 or 19.

type snapCluster struct {
	*closureCluster
}

// failNet makes one kind fail on one group, on top of the cluster of the test.
type failNet struct {
	closureNet
	mu    sync.Mutex
	kind  string
	group int32
}

func (f *failNet) Step(ctx context.Context, g closureGroup, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	f.mu.Lock()
	hit := f.kind != "" && f.kind == req.Kind && f.group == g.Group
	f.mu.Unlock()
	if hit {
		return clonesnap.StepResult{}, errors.New("the server does not answer")
	}
	return f.closureNet.Step(ctx, g, req)
}

func (f *failNet) set(kind string, group int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kind, f.group = kind, group
}

func newSnapCluster(t *testing.T) *snapCluster {
	t.Helper()
	c := &snapCluster{newClosureCluster(t, nil)}
	o := c.o
	ctx := context.Background()
	if _, _, err := o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{
		Clone:             &clonesnap.CloneUpdate{QuietSeconds: intp(20)},
		DatabaseSnapshots: &clonesnap.DatabaseSnapshotsUpdate{Enabled: boolp(true)},
	}); err != nil {
		t.Fatal(err)
	}
	sys := c.in[11].Connect(t, sysdb.Database)
	exec1(t, sys, `INSERT INTO kingres_cp.database_setting (database_name, sharding_enabled, durability, ledger_mode, created_by) VALUES ('shop', false, 'sync', 'off', 'admin')`)
	for id, in := range c.in {
		d := in.Connect(t, "shop")
		exec1(t, d, `CREATE TABLE items (id int PRIMARY KEY, v text)`)
		exec1(t, d, `INSERT INTO items SELECT g, 'g' || $1::int FROM generate_series(1, $2::int) g`, id, 100*id)
		_ = d.Close(ctx)
	}
	o.storageReportOverride = func(_ context.Context, db string) ([]clonesnap.InstanceStorage, error) {
		var out []clonesnap.InstanceStorage
		for _, id := range []int32{11, 12} {
			r := planInstance(id, "primary", clonesnap.ShareNo)
			r.GroupID = id - 10
			r.DatabaseBytes = 8 * clonesnap.MiB
			r.DataDirTotalBytes = 100 * clonesnap.GiB
			out = append(out, r)
		}
		return out, nil
	}
	defs := []task.Definition{o.snapshotCreateDefinition(), o.snapshotDeleteDefinition(), o.snapshotRevertDefinition(), o.reopenDefinition(), o.cloneDefinition()}
	eng, err := task.NewEngine(task.NewMemStore(), defs, task.Options{Holder: "h", Lease: time.Minute, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	o.SetEngine(eng)
	c.eng = eng
	return c
}

// input is the input of a snapshot task whose row has the id; the two groups use the file copy and the WAL log.
func (c *snapCluster) input(id int64, nonce string) snapshotInput {
	return snapshotInput{
		closureInput: closureInput{Database: "shop", Nonce: nonce, Reason: clonesnap.ReasonSnapshot},
		Snapshot:     id, Label: "before", Kind: clonesnap.SnapshotKindManual, Actor: "admin", Servers: []string{"a"},
		Choices: []cloneChoice{
			{Group: 1, Server: "a", Instance: 11, Strategy: clonesnap.StrategyFileCopy, Method: clonesnap.MethodCopy},
			{Group: 2, Server: "a", Instance: 12, Strategy: clonesnap.StrategyWalLog},
		},
	}
}

func (c *snapCluster) run(kind string, subject task.Subject, in any) task.Task {
	c.t.Helper()
	tk, err := c.eng.Submit(context.Background(), kind, subject, in, "admin")
	if err != nil {
		c.t.Fatal(err)
	}
	_ = c.eng.RunNow(context.Background(), tk.ID, nil)
	got, err := c.eng.Get(context.Background(), tk.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	return got
}

func (c *snapCluster) create(in snapshotInput) task.Task {
	c.t.Helper()
	return c.run(KindDatabaseSnapshotCreate, task.Subject{Type: "database", ID: "shop"}, in)
}

func (c *snapCluster) delete(id int64) task.Task {
	c.t.Helper()
	return c.run(KindDatabaseSnapshotDelete, task.Subject{Type: "snapshot", ID: "db:" + strconv.FormatInt(id, 10)}, snapshotDeleteInput{Snapshot: id, Actor: "admin"})
}

// snapNames lists the databases of an instance whose name starts with the prefix of the snapshots.
func (c *snapCluster) snapNames(id int) []string {
	c.t.Helper()
	rows, err := c.in[id].Connect(c.t, "postgres").Query(context.Background(), `SELECT datname FROM pg_catalog.pg_database WHERE datname LIKE 'kingres\_snap\_%' ORDER BY datname`)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		out = append(out, n)
	}
	return out
}

func (c *snapCluster) requireNoSnapshotDatabases(why string) {
	c.t.Helper()
	for id := range c.in {
		if n := c.snapNames(id); len(n) != 0 {
			c.t.Errorf("%s: instance %d still has %v", why, id, n)
		}
	}
}

func (c *snapCluster) state(id int64) (string, bool) {
	var state string
	sys := c.in[11].Connect(c.t, sysdb.Database)
	if err := sys.QueryRow(context.Background(), `SELECT state FROM kingres_cp.db_snapshot WHERE id = $1`, id).Scan(&state); err != nil {
		return "", false
	}
	return state, true
}

// nextID reserves the id of a snapshot like the request does.
func (c *snapCluster) nextID() int64 {
	c.t.Helper()
	id, err := c.o.nextSnapshotID(context.Background())
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// A snapshot on two groups: it is hidden from the first instant (no connection of any role, the service role included), owned by the service role, marked, and never
// listed by the walks that visit the databases of the cluster; the database it came from is open again as it was, the row says ready with the sizes, the topology and the
// extensions, and the list says it can be gone back to (rules 2, 4 and 8, section 12).
func TestIntegrationSnapshotCreate(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	id := c.nextID()
	in := c.input(id, "0123456789ab")
	tk := c.create(in)
	if tk.State != task.Done {
		t.Fatalf("the snapshot: %s %+v", tk.State, tk.Error)
	}
	phys := snapshotName(id, in.Nonce)
	for inst, ins := range c.in {
		pc := ins.Connect(t, "postgres")
		var allow bool
		var lim int
		var comment *string
		var owner string
		if err := pc.QueryRow(ctx, `SELECT datallowconn, datconnlimit, shobj_description(oid, 'pg_database'), pg_get_userbyid(datdba) FROM pg_database WHERE datname = $1`, phys).Scan(&allow, &lim, &comment, &owner); err != nil {
			t.Fatalf("instance %d: the snapshot is not there: %v", inst, err)
		}
		var me string
		_ = pc.QueryRow(ctx, `SELECT current_user`).Scan(&me)
		if allow || comment == nil || *comment != importdb.Marker(phys) || owner != me {
			t.Errorf("instance %d: allowconn %v comment %v owner %q (service role %q)", inst, allow, comment, owner, me)
		}
		// Nobody connects to it, the service role included (12.1).
		if cc, err := pgx.Connect(ctx, ins.DSN(phys)); err == nil {
			_ = cc.Close(ctx)
			t.Errorf("instance %d: a connection to the snapshot was accepted", inst)
		}
		// The walk that the failover and the registration of the standbys make does not list it.
		names, err := importdb.List(ctx, pc)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			if n == phys {
				t.Errorf("instance %d: the walk lists the snapshot", inst)
			}
		}
		// The rows of the source are in the copy: it can be the template of a later clone (12.5).
		exec1(t, pc, `CREATE DATABASE shop_from_snap TEMPLATE `+phys)
		cc, err := pgx.Connect(ctx, ins.DSN("shop_from_snap"))
		if err != nil {
			t.Fatalf("instance %d: %v", inst, err)
		}
		var n int
		if err := cc.QueryRow(ctx, `SELECT count(*) FROM items`).Scan(&n); err != nil || n != 100*inst {
			t.Errorf("instance %d: the rows of the copy: %d %v", inst, n, err)
		}
		_ = cc.Close(ctx)
		exec1(t, pc, `DROP DATABASE shop_from_snap`)
	}
	c.requireOpen("after the snapshot")

	snap, err := c.o.GetDatabaseSnapshot(ctx, "shop", id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.State != "ready" || snap.Kind != "manual" || snap.Label != "before" || snap.TakenAt == nil || snap.ExpiresAt != nil || snap.ClosedMilliseconds == nil || snap.TaskID == nil || *snap.TaskID != tk.ID {
		t.Errorf("the snapshot: %+v", snap)
	}
	if len(snap.Sizes) != 2 || snap.TotalBytes <= 0 || snap.Sizes[0].GroupID != 1 || snap.Sizes[0].InstanceID != 11 || snap.Sizes[1].GroupID != 2 || snap.Sizes[0].Bytes <= 0 {
		t.Errorf("the sizes: %+v total %d", snap.Sizes, snap.TotalBytes)
	}
	if snap.Topology.Groups != 2 || len(snap.Topology.Servers) != 1 || snap.Topology.CatalogTerm != 4 {
		t.Errorf("the topology: %+v", snap.Topology)
	}
	if !snap.CanGoBack || len(snap.CannotGoBackBecause) != 0 {
		t.Errorf("can go back: %v %v", snap.CanGoBack, snap.CannotGoBackBecause)
	}
	list, err := c.o.ListDatabaseSnapshots(ctx, "shop")
	if err != nil || len(list.Items) != 1 || list.Limits.Count != 1 || list.Limits.MaxPerDatabase != 5 || list.Limits.TotalBytes != snap.TotalBytes {
		t.Fatalf("the list: %+v %v", list, err)
	}
	if rec, err := c.o.readClosure(ctx, "shop"); err != nil || rec != nil {
		t.Errorf("the closure record is left: %+v %v", rec, err)
	}
	// A topology that changed since the snapshot is a reason not to go back (13.2), and the list says it.
	c.setFP(func(f *clonesnap.Fingerprint) { f.Term++ })
	if l, err := c.o.ListDatabaseSnapshots(ctx, "shop"); err != nil || l.Items[0].CanGoBack || strings.Join(l.Items[0].CannotGoBackBecause, ",") != "topology_changed" {
		t.Errorf("after a change of the topology: %+v %v", l.Items, err)
	}
	// The count of the databases list and the listing of a database that is gone: the rows are found by their recorded name.
	if got := c.o.SnapshotCounts(ctx)["shop"]; got != 1 {
		t.Errorf("snapshotCount: %d", got)
	}
	c.o.databaseNamesOverride = func(context.Context) ([]string, error) { return nil, nil }
	if l, err := c.o.ListDatabaseSnapshots(ctx, "shop"); err != nil || len(l.Items) != 1 {
		t.Errorf("the snapshots of a database that is gone: %+v %v", l.Items, err)
	}
	if _, err := c.o.ListDatabaseSnapshots(ctx, "never"); problemCode(err) != problem.NotFound {
		t.Errorf("a database with no snapshot that is not there: %v", err)
	}
}

// A copy that fails on the second group leaves nothing: the first group's copy is removed by its marker, the source is open, the row is failed. A drop that cannot reach a
// group leaves the snapshot incomplete, the alert names it, and a delete finishes the removal.
func TestIntegrationSnapshotFailures(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	id := c.nextID()
	in := c.input(id, "ba9876543210")
	in.Choices[1].Strategy = "bogus"
	tk := c.create(in)
	if tk.State != task.Failed {
		t.Fatalf("a copy that fails on one group: %s %+v", tk.State, tk.Error)
	}
	c.requireNoSnapshotDatabases("after a failed copy")
	c.requireOpen("after a failed copy")
	if st, ok := c.state(id); !ok || st != "failed" {
		t.Errorf("the row of a failed snapshot: %q %v", st, ok)
	}
	if l, err := c.o.ListDatabaseSnapshots(ctx, "shop"); err != nil || len(l.Items) != 1 || l.Items[0].CanGoBack || l.Limits.Count != 0 {
		t.Errorf("a failed snapshot is listed, cannot be gone back to and is not counted: %+v %v", l, err)
	}
	if got := c.o.SnapshotCounts(ctx)["shop"]; got != 0 {
		t.Errorf("snapshotCount counts a failed snapshot: %d", got)
	}
	// A failed snapshot can be deleted: no copy exists, the row goes.
	if d := c.delete(id); d.State != task.Done {
		t.Fatalf("the delete of a failed snapshot: %s %+v", d.State, d.Error)
	}
	if _, ok := c.state(id); ok {
		t.Error("the row of the failed snapshot is left")
	}

	// A group that cannot be reached when the copies are removed leaves the snapshot incomplete.
	fn := &failNet{closureNet: c.closureCluster}
	c.o.closureNetOverride = fn
	id = c.nextID()
	in = c.input(id, "00aa11bb22cc")
	in.Choices[1].Strategy = "bogus"
	fn.set(clonesnap.StepDropPrivate, 1)
	if tk := c.create(in); tk.State != task.Failed {
		t.Fatalf("the failure: %s", tk.State)
	}
	if st, _ := c.state(id); st != "incomplete" {
		t.Fatalf("the row after a drop that could not reach group 1: %q", st)
	}
	if n := c.snapNames(11); len(n) != 1 {
		t.Fatalf("the copy of group 1 is expected to be left: %v", n)
	}
	// The alert, raised from the rows, names it; the delete finishes the removal once the group can be reached, and clears it.
	sink := &snapAlerts{}
	if err := c.o.CheckSnapshotAlerts(ctx, sink, time.Now()); err != nil {
		t.Fatal(err)
	}
	want := "database:shop|snapshot:" + strconv.FormatInt(id, 10)
	if got := sink.kinds(AlertSnapshotIncomplete); len(got) != 1 || got[0] != want {
		t.Fatalf("the alert: %v want %s", got, want)
	}
	fn.set("", 0)
	if d := c.delete(id); d.State != task.Done {
		t.Fatalf("the delete of an incomplete snapshot: %s %+v", d.State, d.Error)
	}
	c.requireNoSnapshotDatabases("after the delete")
	if err := c.o.CheckSnapshotAlerts(ctx, sink, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := sink.kinds(AlertSnapshotIncomplete); len(got) != 0 {
		t.Errorf("the alert is not cleared: %v", got)
	}
}

// snapAlerts is the sink of the alerts of a test.
type snapAlerts struct {
	mu   sync.Mutex
	open map[string]string // kind|subject -> severity
}

func (m *snapAlerts) Open(_ context.Context, kinds []string) ([]partsched.OpenAlert, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []partsched.OpenAlert
	for k := range m.open {
		kind, subj, _ := strings.Cut(k, "|")
		for _, want := range kinds {
			if want == kind {
				out = append(out, partsched.OpenAlert{Kind: kind, Subject: subj})
			}
		}
	}
	return out, nil
}

func (m *snapAlerts) Raise(_ context.Context, kind, severity, subject, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.open == nil {
		m.open = map[string]string{}
	}
	m.open[kind+"|"+subject] = severity
	return nil
}

func (m *snapAlerts) Clear(_ context.Context, kind, subject string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.open, kind+"|"+subject)
	return nil
}

func (m *snapAlerts) kinds(kind string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k := range m.open {
		if kd, subj, _ := strings.Cut(k, "|"); kd == kind {
			out = append(out, subj)
		}
	}
	sort.Strings(out)
	return out
}

// The delete: allowed with the part off, drops the copies on every group, and tolerates a group whose server has left the cluster (the topology no longer has it): that group
// is named in the detail and the row goes.
func TestIntegrationSnapshotDelete(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	id := c.nextID()
	if tk := c.create(c.input(id, "0123456789ab")); tk.State != task.Done {
		t.Fatalf("the snapshot: %s %+v", tk.State, tk.Error)
	}
	// Part off: the delete goes on.
	if _, _, err := c.o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{DatabaseSnapshots: &clonesnap.DatabaseSnapshotsUpdate{Enabled: boolp(false)}}); err != nil {
		t.Fatal(err)
	}
	// The confirmation is the label, or the id when there is none.
	if _, err := c.o.DeleteDatabaseSnapshot(ctx, "shop", id, "wrong", "admin"); problemCode(err) != problem.ValidationFailed {
		t.Errorf("a wrong confirmation: %v", err)
	}
	if _, err := c.o.DeleteDatabaseSnapshot(ctx, "other", id, "before", "admin"); problemCode(err) != problem.NotFound {
		t.Errorf("a snapshot of another database: %v", err)
	}
	// Group 2 left the cluster: the topology has only group 1 when the delete runs.
	c.setFP(func(f *clonesnap.Fingerprint) {
		f.Nodes = f.Nodes[:1]
		f.Primaries = f.Primaries[:1]
	})
	d := c.delete(id)
	if d.State != task.Done {
		t.Fatalf("the delete: %s %+v", d.State, d.Error)
	}
	if !strings.Contains(d.Detail, "group 2") {
		t.Errorf("the detail does not name the group that left: %q", d.Detail)
	}
	if n := c.snapNames(11); len(n) != 0 {
		t.Errorf("group 1 still has %v", n)
	}
	if n := c.snapNames(12); len(n) != 1 {
		t.Errorf("group 2 (a server that left) is not touched: %v", n)
	}
	if _, ok := c.state(id); ok {
		t.Error("the row is left")
	}
	// A snapshot that does not exist is 404 for the request and for the task.
	if _, err := c.o.DeleteDatabaseSnapshot(ctx, "shop", id, strconv.FormatInt(id, 10), "admin"); problemCode(err) != problem.NotFound {
		t.Errorf("a snapshot that is gone: %v", err)
	}
	if d := c.delete(999); d.State != task.Failed {
		t.Errorf("a task for a snapshot that does not exist: %s", d.State)
	}
}

// The request: the part off is refused, the count and the share are limits that refuse a new snapshot, and a request that passes starts the task and the snapshot has the
// expiry that the request or the setting gave (never, by default).
func TestIntegrationSnapshotRequestAndLimits(t *testing.T) {
	c := newSnapCluster(t)
	o := c.o
	ctx := context.Background()
	req := clonesnap.SnapshotRequest{Database: "shop", Label: "one", AcknowledgeClosure: true, ExpectedClosedSecondsMax: 1000}
	// su2 is a superuser of the test instance, app is a role that is neither the owner nor a superuser.
	if _, err := o.CreateDatabaseSnapshot(ctx, clonesnap.SnapshotRequest{Database: "nothere", AcknowledgeClosure: true}, "su2"); problemCode(err) != problem.NotFound {
		t.Errorf("a database that is not there: %v", err)
	}
	if _, err := o.CreateDatabaseSnapshot(ctx, clonesnap.SnapshotRequest{Database: "shop"}, "su2"); problemCode(err) != problem.ValidationFailed {
		t.Errorf("no acknowledgement: %v", err)
	}
	long := strings.Repeat("x", clonesnap.SnapshotMaxLabel+1)
	if _, err := o.CreateDatabaseSnapshot(ctx, clonesnap.SnapshotRequest{Database: "shop", Label: long, AcknowledgeClosure: true}, "su2"); problemCode(err) != problem.ValidationFailed {
		t.Errorf("a label that is too long: %v", err)
	}
	if _, err := o.CreateDatabaseSnapshot(ctx, clonesnap.SnapshotRequest{Database: "shop", AcknowledgeClosure: true, ExpireAfterDays: intp(-1)}, "su2"); problemCode(err) != problem.ValidationFailed {
		t.Errorf("a negative expiry: %v", err)
	}
	if _, err := o.CreateDatabaseSnapshot(ctx, req, "app"); problemCode(err) != problem.Forbidden {
		t.Errorf("a role that cannot act as the owner: %v", err)
	}
	if _, _, err := o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{DatabaseSnapshots: &clonesnap.DatabaseSnapshotsUpdate{Enabled: boolp(false)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.CreateDatabaseSnapshot(ctx, req, "su2"); problemCode(err) != problem.CloneSnapshotDisabled {
		t.Errorf("the part off: %v", err)
	}
	if _, _, err := o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{DatabaseSnapshots: &clonesnap.DatabaseSnapshotsUpdate{Enabled: boolp(true), MaxPerDatabase: intp(1)}}); err != nil {
		t.Fatal(err)
	}

	// A request that passes: the task runs, the snapshot is ready with the expiry the request gave.
	req.ExpireAfterDays = intp(30)
	tk, err := o.CreateDatabaseSnapshot(ctx, req, "su2")
	if err != nil {
		t.Fatal(err)
	}
	got := c.wait(tk.ID)
	if got.State != task.Done {
		t.Fatalf("the snapshot of the request: %s %+v", got.State, got.Error)
	}
	var first clonesnap.Fingerprint
	_ = first
	list, err := o.ListDatabaseSnapshots(ctx, "shop")
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("the list: %+v %v", list, err)
	}
	s := list.Items[0]
	if s.ExpiresAt == nil || s.ExpiresAt.Sub(time.Now().Add(30*24*time.Hour)) > time.Minute || s.ExpiresAt.Sub(time.Now().Add(30*24*time.Hour)) < -time.Minute || s.TakenBy != "su2" || s.Label != "one" {
		t.Errorf("the snapshot of the request: %+v", s)
	}
	// The count limit: one is the most, so the second is refused and nothing starts.
	if _, err := o.CreateDatabaseSnapshot(ctx, req, "su2"); problemCode(err) != problem.SnapshotLimit {
		t.Fatalf("a second snapshot with maxPerDatabase 1: %v", err)
	}
	// A delete makes room again; the share limit then refuses on the size of what is held.
	if d := c.delete(s.ID); d.State != task.Done {
		t.Fatalf("the delete: %s", d.State)
	}
	if _, _, err := o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{DatabaseSnapshots: &clonesnap.DatabaseSnapshotsUpdate{MaxPerDatabase: intp(5), MaxBytesPercent: intp(5)}}); err != nil {
		t.Fatal(err)
	}
	// 8 MiB of 100 GiB is far under 5 percent, so it passes; a disk of 100 MiB does not.
	o.storageReportOverride = func(_ context.Context, db string) ([]clonesnap.InstanceStorage, error) {
		r := planInstance(11, "primary", clonesnap.ShareNo)
		r.GroupID = 1
		r.DatabaseBytes = 8 * clonesnap.MiB
		r.DataDirTotalBytes = 100 * clonesnap.MiB
		return []clonesnap.InstanceStorage{r}, nil
	}
	if _, err := o.CreateDatabaseSnapshot(ctx, req, "su2"); problemCode(err) != problem.SnapshotLimit {
		t.Fatalf("a snapshot over the share of the disk: %v", err)
	}
	if c.snapNames(11) != nil && len(c.snapNames(11)) != 0 {
		t.Errorf("a refused request left a copy: %v", c.snapNames(11))
	}
}

// wait polls a task that StartTask ran in the background until it is finished.
func (c *snapCluster) wait(id int64) task.Task {
	c.t.Helper()
	deadline := time.Now().Add(4 * time.Minute)
	for time.Now().Before(deadline) {
		tk, err := c.eng.Get(context.Background(), id)
		if err != nil {
			c.t.Fatal(err)
		}
		switch tk.State {
		case task.Done, task.Failed:
			return tk
		}
		time.Sleep(100 * time.Millisecond)
	}
	c.t.Fatalf("task %d did not finish", id)
	return task.Task{}
}

// The update changes the label, the note and the expiry, and null clears the date; the confirmation of a delete follows the label.
func TestIntegrationSnapshotUpdate(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	id := c.nextID()
	if tk := c.create(c.input(id, "0123456789ab")); tk.State != task.Done {
		t.Fatalf("the snapshot: %s", tk.State)
	}
	str := func(s string) *string { return &s }
	when := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	s, err := c.o.UpdateDatabaseSnapshot(ctx, "shop", id, clonesnap.SnapshotUpdate{Label: str("renamed"), Note: str("the release"), ExpiresSet: true, ExpiresAt: &when})
	if err != nil || s.Label != "renamed" || s.Note != "the release" || s.ExpiresAt == nil || s.ExpiresAt.UTC().Format(time.RFC3339) != when {
		t.Fatalf("the update: %+v %v", s, err)
	}
	// A member that is absent is left as it is.
	s, err = c.o.UpdateDatabaseSnapshot(ctx, "shop", id, clonesnap.SnapshotUpdate{Note: str("")})
	if err != nil || s.Label != "renamed" || s.Note != "" || s.ExpiresAt == nil {
		t.Fatalf("a note only: %+v %v", s, err)
	}
	// null clears the date.
	s, err = c.o.UpdateDatabaseSnapshot(ctx, "shop", id, clonesnap.SnapshotUpdate{ExpiresSet: true})
	if err != nil || s.ExpiresAt != nil {
		t.Fatalf("the date cleared: %+v %v", s, err)
	}
	for name, u := range map[string]clonesnap.SnapshotUpdate{
		"nothing":      {},
		"a bad time":   {ExpiresSet: true, ExpiresAt: str("tomorrow")},
		"a long label": {Label: str(strings.Repeat("x", clonesnap.SnapshotMaxLabel+1))},
		"a long note":  {Note: str(strings.Repeat("x", clonesnap.SnapshotMaxNote+1))},
	} {
		if _, err := c.o.UpdateDatabaseSnapshot(ctx, "shop", id, u); problemCode(err) != problem.ValidationFailed {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := c.o.UpdateDatabaseSnapshot(ctx, "shop", id+100, clonesnap.SnapshotUpdate{Label: str("x")}); problemCode(err) != problem.NotFound {
		t.Errorf("a snapshot that is not there: %v", err)
	}
	// The expiring alert: a date within 14 days raises it, a date further off does not, and clearing the date clears it.
	sink := &snapAlerts{}
	soon := time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
	if _, err := c.o.UpdateDatabaseSnapshot(ctx, "shop", id, clonesnap.SnapshotUpdate{ExpiresSet: true, ExpiresAt: &soon}); err != nil {
		t.Fatal(err)
	}
	if err := c.o.CheckSnapshotAlerts(ctx, sink, time.Now()); err != nil || len(sink.kinds(AlertSnapshotExpiring)) != 1 {
		t.Fatalf("the expiring alert: %v %v", sink.kinds(AlertSnapshotExpiring), err)
	}
	far := time.Now().Add(90 * 24 * time.Hour).UTC().Format(time.RFC3339)
	_, _ = c.o.UpdateDatabaseSnapshot(ctx, "shop", id, clonesnap.SnapshotUpdate{ExpiresSet: true, ExpiresAt: &far})
	if err := c.o.CheckSnapshotAlerts(ctx, sink, time.Now()); err != nil || len(sink.kinds(AlertSnapshotExpiring)) != 0 {
		t.Fatalf("the alert for a date far off: %v %v", sink.kinds(AlertSnapshotExpiring), err)
	}
}

// The expiry job (12.4): it deletes only a snapshot that has a date that has passed, at most one per run, with the actor system, never while a layout task, a failover or a
// closure is unfinished, and never with the part off. A snapshot with no date is never touched, however old.
func TestIntegrationSnapshotExpiry(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	sys := c.in[11].Connect(t, sysdb.Database)
	var ids []int64
	for i, nonce := range []string{"0123456789ab", "1123456789ab", "2123456789ab"} {
		id := c.nextID()
		in := c.input(id, nonce)
		in.Label = fmt.Sprintf("s%d", i)
		if tk := c.create(in); tk.State != task.Done {
			t.Fatalf("snapshot %d: %s %+v", i, tk.State, tk.Error)
		}
		ids = append(ids, id)
	}
	past := time.Now().Add(-time.Hour)
	// ids[0] has a date that has passed, ids[1] a date in the future, ids[2] none and is the oldest in effect.
	exec1(t, sys, `UPDATE kingres_cp.db_snapshot SET expires_at = $2 WHERE id = $1`, ids[0], past)
	exec1(t, sys, `UPDATE kingres_cp.db_snapshot SET expires_at = now() + interval '30 days' WHERE id = $1`, ids[1])
	exec1(t, sys, `UPDATE kingres_cp.db_snapshot SET created_at = now() - interval '400 days', taken_at = now() - interval '400 days' WHERE id = $1`, ids[2])

	// A layout task is unfinished: the job gives way.
	exec1(t, sys, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, created_by) VALUES ('rebalance', 'running', 'rebalance', 'x', '{}', 'admin')`)
	if got, err := c.o.ExpireSnapshots(ctx, time.Now()); err != nil || got != 0 {
		t.Fatalf("with a layout task: %d %v", got, err)
	}
	exec1(t, sys, `DELETE FROM kingres_cp.task WHERE kind = 'rebalance'`)
	// A closure is unfinished: the job gives way.
	exec1(t, sys, `INSERT INTO kingres_cp.db_closure (database_name, task_id, reason, deadline_at, stage, nonce, fingerprint) VALUES ('shop', 99, 'clone', now() + interval '1 hour', 'door', '0123456789ab', '{}')`)
	if got, err := c.o.ExpireSnapshots(ctx, time.Now()); err != nil || got != 0 {
		t.Fatalf("with a closure: %d %v", got, err)
	}
	exec1(t, sys, `DELETE FROM kingres_cp.db_closure WHERE database_name = 'shop'`)
	// The part off: nothing.
	if _, _, err := c.o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{DatabaseSnapshots: &clonesnap.DatabaseSnapshotsUpdate{Enabled: boolp(false)}}); err != nil {
		t.Fatal(err)
	}
	if got, err := c.o.ExpireSnapshots(ctx, time.Now()); err != nil || got != 0 {
		t.Fatalf("with the part off: %d %v", got, err)
	}
	if _, _, err := c.o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{DatabaseSnapshots: &clonesnap.DatabaseSnapshotsUpdate{Enabled: boolp(true)}}); err != nil {
		t.Fatal(err)
	}
	// Now it deletes the one with the passed date, and only it, as the actor system.
	tk, err := c.o.expireSnapshots(ctx, time.Now())
	if err != nil || tk.Kind != KindDatabaseSnapshotDelete || tk.SubjectID != "db:"+strconv.FormatInt(ids[0], 10) || tk.CreatedBy != "system" {
		t.Fatalf("the expiry: %+v %v (want snapshot %d, created by system)", tk, err, ids[0])
	}
	// The engine of the test keeps its tasks in memory: the delete is awaited there.
	deadline := time.Now().Add(2 * time.Minute)
	for {
		if _, ok := c.state(ids[0]); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the expired snapshot is not deleted")
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, id := range ids[1:] {
		if st, ok := c.state(id); !ok || st != "ready" {
			t.Errorf("snapshot %d must be untouched: %q %v", id, st, ok)
		}
	}
	// Nothing else is due: the one with a future date and the old one with no date are left, whatever their age.
	if got, err := c.o.ExpireSnapshots(ctx, time.Now()); err != nil || got != 0 {
		t.Fatalf("a snapshot with no date or a future date was chosen: %d %v", got, err)
	}
	if got, err := c.o.ExpireSnapshots(ctx, time.Now().Add(31*24*time.Hour)); err != nil || got != ids[1] {
		t.Fatalf("a month later the second is due: %d %v", got, err)
	}
	// The expiry takes the database it names: wait for the second delete, then the third is still there.
	deadline = time.Now().Add(2 * time.Minute)
	for {
		if _, ok := c.state(ids[1]); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the second expired snapshot is not deleted")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st, ok := c.state(ids[2]); !ok || st != "ready" {
		t.Errorf("the snapshot with no date: %q %v", st, ok)
	}
}
