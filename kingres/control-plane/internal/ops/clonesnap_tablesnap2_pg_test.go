// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The refusals of 14.1 and the limits of 14.4, each by itself, and the part switched off; nothing is made for a refusal.
func TestIntegrationTableSnapshotRefusals(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	c.makeOrders(50)
	d := c.in[11].Connect(t, "shop")
	sys := c.in[11].Connect(t, sysdb.Database)
	for _, q := range []string{
		"CREATE TABLE parted (id int, d date) PARTITION BY RANGE (d)",
		"CREATE TABLE parted_2026 PARTITION OF parted FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')",
		"CREATE UNLOGGED TABLE quick (id int)",
		"CREATE VIEW v AS SELECT * FROM orders",
		"CREATE ROLE devrole",
		"CREATE FUNCTION chk(int) RETURNS bool LANGUAGE sql AS 'SELECT $1 > 0'",
		"ALTER FUNCTION chk(int) OWNER TO devrole",
		"CREATE DOMAIN posint AS int CHECK (chk(VALUE))",
		"CREATE TABLE coded (a posint)",
	} {
		exec1(t, d, q)
	}
	ask := func(schema, table string) error {
		_, err := o.CreateTableSnapshot(ctx, clonesnap.TableSnapshotRequest{Database: "shop", Schema: schema, Table: table}, "su2")
		return err
	}
	// Off by default: the plan and the request are 403, with nothing asked of the database.
	if _, err := o.TableSnapshotPlan(ctx, "shop", "public", "orders"); problemCode(err) != problem.CloneSnapshotDisabled {
		t.Errorf("the plan with the part off: %v", err)
	}
	if err := ask("public", "orders"); problemCode(err) != problem.CloneSnapshotDisabled {
		t.Errorf("a request with the part off: %v", err)
	}
	c.enableTableSnapshots(nil)
	for _, tc := range []struct {
		name, schema, table string
		want                problem.Code
	}{
		{"a table that does not exist", "public", "nothere", problem.NotFound},
		{"a partition", "public", "parted_2026", problem.TableNotSupported},
		{"an unlogged table", "public", "quick", problem.TableNotSupported},
		{"a view", "public", "v", problem.TableNotSupported},
		{"a table of the system", "pg_catalog", "pg_class", problem.TableNotSupported},
		{"a table that reaches code of a role that is not a superuser", "public", "coded", problem.TableHasCode},
	} {
		if err := ask(tc.schema, tc.table); problemCode(err) != tc.want {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	if _, err := o.CreateTableSnapshot(ctx, clonesnap.TableSnapshotRequest{Database: "nodb", Schema: "public", Table: "orders"}, "su2"); problemCode(err) != problem.NotFound {
		t.Errorf("a database that does not exist: %v", err)
	}
	if _, err := o.CreateTableSnapshot(ctx, clonesnap.TableSnapshotRequest{Database: "shop", Schema: "public", Table: "orders", Label: strings.Repeat("x", 81)}, "su2"); problemCode(err) != problem.ValidationFailed {
		t.Errorf("a long label: %v", err)
	}
	// A role that cannot read the table cannot have it copied.
	if _, err := o.CreateTableSnapshot(ctx, clonesnap.TableSnapshotRequest{Database: "shop", Schema: "public", Table: "orders"}, "app"); problemCode(err) != problem.Forbidden {
		t.Errorf("a role that cannot read: %v", err)
	}
	// A closed database.
	if ok, err := o.writeClosure(ctx, closureRecord{Database: "shop", Task: 99, Reason: clonesnap.ReasonClone, Nonce: "ffffffffffff", DeadlineAt: time.Now().Add(time.Hour), FP: clonesnap.Fingerprint{Term: 4}}); err != nil || !ok {
		t.Fatalf("the record: %v %v", ok, err)
	}
	if err := ask("public", "orders"); problemCode(err) != problem.DatabaseClosed {
		t.Errorf("a closed database: %v", err)
	}
	if err := o.deleteClosure(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := sys.QueryRow(ctx, "SELECT count(*) FROM kingres_cp.table_snapshot").Scan(&n); err != nil || n != 0 {
		t.Errorf("a refusal made %d rows (%v)", n, err)
	}
	var left bool
	if err := d.QueryRow(ctx, "SELECT to_regnamespace('kingres_snapshot') IS NOT NULL").Scan(&left); err != nil || left {
		t.Errorf("a refusal made the schema of the snapshots: %v %v", left, err)
	}

	// The limits: one snapshot per table, and a size.
	c.enableTableSnapshots(func(u *clonesnap.TableSnapshotsUpdate) { u.MaxPerTable = intp(1) })
	if tk, err := c.createTableSnapshot("one"); err != nil || tk.State != task.Done {
		t.Fatalf("the first snapshot: %v %+v", err, tk)
	}
	if _, err := c.createTableSnapshot("two"); problemCode(err) != problem.SnapshotLimit {
		t.Errorf("the second snapshot over maxPerTable: %v", err)
	}
	plan, err := o.TableSnapshotPlan(ctx, "shop", "public", "orders")
	if err != nil || len(plan.Refusals) != 1 || plan.Refusals[0].Code != "snapshot_limit" || plan.Snapshots != 1 || len(plan.Warnings) == 0 {
		t.Errorf("the plan over the count: %+v %v", plan, err)
	}
	exec1(t, d, "INSERT INTO orders (id) SELECT g FROM generate_series(1000, 60000) g")
	c.enableTableSnapshots(func(u *clonesnap.TableSnapshotsUpdate) { u.MaxPerTable = intp(5); u.MaxBytes = int64p(1 << 20) })
	if _, err := c.createTableSnapshot("big"); problemCode(err) != problem.SnapshotLimit {
		t.Errorf("a table over maxBytes: %v", err)
	}
}

// A copy that fails leaves the row as failed (for the console to show why) and no table in the schema of the snapshots, and the structure operations of the console are refused
// while the table has a snapshot that holds it (14.5); the drop of a database takes the rows of its snapshots with it.
func TestIntegrationTableSnapshotFailureAndTheStructureRefusal(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	c.enableTableSnapshots(nil)
	c.makeOrders(20)
	d := c.in[11].Connect(t, "shop")
	sys := c.in[11].Connect(t, sysdb.Database)

	// A snapshot that was half made: the row, the table, and a task that failed.
	exec1(t, sys, `INSERT INTO kingres_cp.table_snapshot (id, database_name, schema_name, table_name, state, table_class, snapshot_table, signature, bound_table_oid, taken_by)
		OVERRIDING SYSTEM VALUE VALUES (50, 'shop', 'public', 'orders', 'creating', 'ordinary', 't50_0123456789ab', 'x', 1, 'su2')`)
	exec1(t, d, "CREATE SCHEMA kingres_snapshot")
	exec1(t, d, "CREATE TABLE kingres_snapshot.t50_0123456789ab (id int)")
	o.tsOnFail(ctx, task.Task{ID: 77, Input: []byte(`{"database":"shop","schema":"public","table":"orders","tableClass":"ordinary","snapshotId":50,"nonce":"0123456789ab","actor":"su2"}`)})
	var there bool
	var state string
	if err := d.QueryRow(ctx, "SELECT to_regclass('kingres_snapshot.t50_0123456789ab') IS NOT NULL").Scan(&there); err != nil || there {
		t.Errorf("the table of the failed snapshot is left: %v %v", there, err)
	}
	if err := sys.QueryRow(ctx, "SELECT state FROM kingres_cp.table_snapshot WHERE id = 50").Scan(&state); err != nil || state != "failed" {
		t.Errorf("the row of the failed snapshot: %q %v", state, err)
	}
	// A failed snapshot holds no table: the structure operations are not refused for it.
	if err := o.refuseWhileTableSnapshots(ctx, "table.alter", "table", "shop/public.orders"); err != nil {
		t.Errorf("a failed snapshot refuses an operation: %v", err)
	}
	if tk, err := c.createTableSnapshot("real"); err != nil || tk.State != task.Done {
		t.Fatalf("the snapshot: %v %+v", err, tk)
	}
	for _, kind := range []string{"table.alter", "table.undistribute", "table.distribute", "table.partition", "table.setStorage"} {
		if err := o.refuseWhileTableSnapshots(ctx, kind, "table", "shop/public.orders"); problemCode(err) != problem.TableHasSnapshots {
			t.Errorf("%s with a snapshot: %v", kind, err)
		}
	}
	for _, kind := range []string{"table.import", "partition.maintain", "table.export"} {
		if err := o.refuseWhileTableSnapshots(ctx, kind, "table", "shop/public.orders"); err != nil {
			t.Errorf("%s is refused by a snapshot: %v", kind, err)
		}
	}
	if err := o.refuseWhileTableSnapshots(ctx, "table.alter", "table", "shop/public.items"); err != nil {
		t.Errorf("another table: %v", err)
	}
	// The opt-in deleteSnapshots (choice 75): the snapshots of that table are deleted, the table is dropped and the row is gone, and nothing of another table or kind is touched.
	if n, err := o.deleteTableSnapshotsFor(ctx, "table.import", "table", "shop/public.orders", "su2"); err != nil || n != 0 {
		t.Errorf("a kind that does not change the structure deleted %d: %v", n, err)
	}
	if n, err := o.deleteTableSnapshotsFor(ctx, "table.alter", "table", "shop/public.items", "su2"); err != nil || n != 0 {
		t.Errorf("another table deleted %d: %v", n, err)
	}
	if n, err := o.deleteTableSnapshotsFor(ctx, "table.alter", "table", "shop/public.orders", "su2"); err != nil || n != 1 {
		t.Fatalf("the opt-in deleted %d: %v", n, err)
	}
	var left int
	if err := sys.QueryRow(ctx, "SELECT count(*) FROM kingres_cp.table_snapshot WHERE database_name = 'shop' AND table_name = 'orders' AND state <> 'failed'").Scan(&left); err != nil || left != 0 {
		t.Errorf("rows left: %d %v", left, err)
	}
	if err := d.QueryRow(ctx, "SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'kingres_snapshot'").Scan(&left); err != nil || left != 0 {
		t.Errorf("snapshot tables left: %d %v", left, err)
	}
	if err := o.refuseWhileTableSnapshots(ctx, "table.alter", "table", "shop/public.orders"); err != nil {
		t.Errorf("the table is still held after the opt-in: %v", err)
	}
	// The drop of a database takes the rows of its snapshots with it.
	exec1(t, sys, `INSERT INTO kingres_cp.table_snapshot (database_name, schema_name, table_name, state, table_class, snapshot_table, signature, bound_table_oid, taken_by) VALUES ('gone', 'public', 't', 'ready', 'ordinary', 't1_x', 'x', 1, 'su2')`)
	if err := o.stepDropSettings(ctx, &task.Env{Task: task.Task{Input: []byte(`{"name":"gone"}`)}}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := sys.QueryRow(ctx, "SELECT count(*) FROM kingres_cp.table_snapshot WHERE database_name = 'gone'").Scan(&n); err != nil || n != 0 {
		t.Errorf("the rows of the dropped database are left: %d %v", n, err)
	}
}

// The registry is rebuilt from what the database holds (13.3 step 10): a row that no table backs is removed, a snapshot table that has no row gets one from its comment (the id,
// the label, the class and the counts kept), and a table of the schema that was never finished is dropped.
func TestIntegrationReconcileTableSnapshots(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	c.enableTableSnapshots(nil)
	c.makeOrders(30)
	d := c.in[11].Connect(t, "shop")
	sys := c.in[11].Connect(t, sysdb.Database)

	if k, a, r, err := o.ReconcileTableSnapshots(ctx, "shop"); err != nil || k+a+r != 0 {
		t.Fatalf("a database with no snapshot: %d %d %d %v", k, a, r, err)
	}
	if tk, err := c.createTableSnapshot("kept"); err != nil || tk.State != task.Done {
		t.Fatalf("the first: %v %+v", err, tk)
	}
	if tk, err := c.createTableSnapshot("lost-row"); err != nil || tk.State != task.Done {
		t.Fatalf("the second: %v %+v", err, tk)
	}
	list, _ := o.ListTableSnapshots(ctx, "shop", "public", "orders")
	if len(list.Items) != 2 {
		t.Fatalf("the list: %+v", list)
	}
	byLabel := map[string]int64{}
	for _, s := range list.Items {
		byLabel[s.Label] = s.ID
	}
	// The registry says what the future of the database knew: the row of the second snapshot is gone, a row of a snapshot that the restored database never had is there, and
	// the restored database has a table that was being made.
	exec1(t, sys, "DELETE FROM kingres_cp.table_snapshot WHERE id = $1", byLabel["lost-row"])
	exec1(t, sys, `INSERT INTO kingres_cp.table_snapshot (id, database_name, schema_name, table_name, state, table_class, snapshot_table, signature, bound_table_oid, taken_by) OVERRIDING SYSTEM VALUE
		VALUES (9000, 'shop', 'public', 'orders', 'ready', 'ordinary', 't9000_0123456789ab', 'x', 1, 'su2')`)
	exec1(t, d, "CREATE TABLE kingres_snapshot.t9001_0123456789ab (id int)")
	exec1(t, d, `COMMENT ON TABLE kingres_snapshot.t9001_0123456789ab IS '{"kingresTableSnapshot": 9001}'`)
	kept, added, removed, err := o.ReconcileTableSnapshots(ctx, "shop")
	if err != nil || kept != 1 || added != 1 || removed != 1 {
		t.Fatalf("reconcile: kept %d added %d removed %d %v", kept, added, removed, err)
	}
	var label, class string
	var rows *int64
	if err := sys.QueryRow(ctx, "SELECT label, table_class, rows_total FROM kingres_cp.table_snapshot WHERE id = $1", byLabel["lost-row"]).Scan(&label, &class, &rows); err != nil || label != "lost-row" || class != "ordinary" || rows == nil || *rows != 30 {
		t.Errorf("the rebuilt row: %q %q %v %v", label, class, rows, err)
	}
	var n int
	if err := sys.QueryRow(ctx, "SELECT count(*) FROM kingres_cp.table_snapshot WHERE id = 9000").Scan(&n); err != nil || n != 0 {
		t.Errorf("the row that no table backs is left: %d %v", n, err)
	}
	var there bool
	if err := d.QueryRow(ctx, "SELECT to_regclass('kingres_snapshot.t9001_0123456789ab') IS NOT NULL").Scan(&there); err != nil || there {
		t.Errorf("the table that was never finished is left: %v %v", there, err)
	}
	// Idempotent.
	if k, a, r, err := o.ReconcileTableSnapshots(ctx, "shop"); err != nil || k != 2 || a != 0 || r != 0 {
		t.Errorf("a second reconcile: %d %d %d %v", k, a, r, err)
	}
	// The rebuilt snapshot can be deleted and its table is dropped.
	if _, err := o.DeleteTableSnapshot(ctx, "shop", "public", "orders", byLabel["lost-row"], "lost-row", "su2"); err != nil {
		t.Fatal(err)
	}
	o.wg.Wait()
}

// The expiry job deletes a snapshot of a table that has a date that has passed, one per tick, only while the part is on, and never one without a date.
func TestIntegrationExpireTableSnapshots(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	c.enableTableSnapshots(nil)
	c.makeOrders(10)
	sys := c.in[11].Connect(t, sysdb.Database)
	if tk, err := c.createTableSnapshot("old"); err != nil || tk.State != task.Done {
		t.Fatalf("the first: %v %+v", err, tk)
	}
	if tk, err := c.createTableSnapshot("forever"); err != nil || tk.State != task.Done {
		t.Fatalf("the second: %v %+v", err, tk)
	}
	if id, err := o.ExpireTableSnapshots(ctx, time.Now().Add(1000*time.Hour)); err != nil || id != 0 {
		t.Errorf("a snapshot with no date is deleted: %d %v", id, err)
	}
	var oldID int64
	if err := sys.QueryRow(ctx, "UPDATE kingres_cp.table_snapshot SET expires_at = now() - interval '1 hour' WHERE label = 'old' RETURNING id").Scan(&oldID); err != nil {
		t.Fatal(err)
	}
	c.enableTableSnapshots(func(u *clonesnap.TableSnapshotsUpdate) { u.Enabled = boolp(false) })
	if id, err := o.ExpireTableSnapshots(ctx, time.Now()); err != nil || id != 0 {
		t.Errorf("the part is off and a snapshot was deleted: %d %v", id, err)
	}
	c.enableTableSnapshots(nil)
	id, err := o.ExpireTableSnapshots(ctx, time.Now())
	if err != nil || id != oldID {
		t.Fatalf("the expired snapshot: %d (want %d) %v", id, oldID, err)
	}
	o.wg.Wait()
	var n int
	if err := sys.QueryRow(ctx, "SELECT count(*) FROM kingres_cp.table_snapshot WHERE database_name = 'shop'").Scan(&n); err != nil || n != 1 {
		t.Errorf("the snapshots left: %d %v", n, err)
	}
}

// A schema kingres_snapshot that a role of the tenant made first is not used: its owner could drop and rename what is in it. The task fails, makes no table and leaves the row failed.
func TestIntegrationTableSnapshotRefusesAForeignSchema(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableTableSnapshots(nil)
	c.makeOrders(10)
	d := c.in[11].Connect(t, "shop")
	exec1(t, d, "CREATE ROLE tenant")
	exec1(t, d, "CREATE SCHEMA kingres_snapshot AUTHORIZATION tenant")
	tk, err := c.createTableSnapshot("x")
	if err != nil {
		t.Fatal(err)
	}
	if tk.State != task.Failed || tk.Error == nil || !strings.Contains(tk.Error.Message, "not owned by a superuser") {
		t.Fatalf("the snapshot: %s %+v", tk.State, tk.Error)
	}
	var n int
	if err := d.QueryRow(ctx, "SELECT count(*) FROM pg_class WHERE relnamespace = 'kingres_snapshot'::regnamespace").Scan(&n); err != nil || n != 0 {
		t.Errorf("a table was made in the schema of the tenant: %d %v", n, err)
	}
	sys := c.in[11].Connect(t, sysdb.Database)
	var state string
	if err := sys.QueryRow(ctx, "SELECT state FROM kingres_cp.table_snapshot WHERE database_name = 'shop'").Scan(&state); err != nil || state != "failed" {
		t.Errorf("the row: %q %v", state, err)
	}
}

// A going back to a snapshot of the database rebuilds the registry of the table snapshots from the database that took the name: the table snapshot that was taken before the
// database snapshot is there, the one taken after it is in the kept state and its row is gone (13.3 step 10, 14.2).
func TestIntegrationGoBackRebuildsTheTableSnapshots(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	c.enableTableSnapshots(nil)
	c.makeOrders(40)
	sys := c.in[11].Connect(t, sysdb.Database)
	if tk, err := c.createTableSnapshot("before-the-database-snapshot"); err != nil || tk.State != task.Done {
		t.Fatalf("the first table snapshot: %v %+v", err, tk)
	}
	snap, _ := c.takeSnapshot("0123456789ab")
	if tk, err := c.createTableSnapshot("after-the-database-snapshot"); err != nil || tk.State != task.Done {
		t.Fatalf("the second table snapshot: %v %+v", err, tk)
	}
	var n int
	if err := sys.QueryRow(ctx, "SELECT count(*) FROM kingres_cp.table_snapshot WHERE database_name = 'shop'").Scan(&n); err != nil || n != 2 {
		t.Fatalf("the rows before: %d %v", n, err)
	}
	tk, err := c.goBack(snap, "swap")
	if err != nil || tk.State != task.Done {
		t.Fatalf("going back: %v %+v", err, tk)
	}
	list, err := o.ListTableSnapshots(ctx, "shop", "public", "orders")
	if err != nil || len(list.Items) != 1 || list.Items[0].Label != "before-the-database-snapshot" || list.Items[0].State != "ready" {
		t.Fatalf("the table snapshots after going back: %+v %v", list, err)
	}
	// The snapshot table of the one that is left is in the database that took the name, and the other one is not.
	d := c.in[11].Connect(t, "shop")
	var tables int
	if err := d.QueryRow(ctx, "SELECT count(*) FROM pg_class WHERE relnamespace = 'kingres_snapshot'::regnamespace AND relkind = 'r'").Scan(&tables); err != nil || tables != 1 {
		t.Errorf("the tables of the schema of the snapshots: %d %v", tables, err)
	}
	// The one that is left can be deleted and its table is dropped.
	del, err := o.DeleteTableSnapshot(ctx, "shop", "public", "orders", list.Items[0].ID, "before-the-database-snapshot", "su2")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.wait(del.ID); got.State != task.Done {
		t.Fatalf("the delete: %s %+v", got.State, got.Error)
	}
	o.wg.Wait()
}

// The version check of a distributed table's snapshot (14.3, 15.3): kingres_shard 0.11 on every group. The functions of the extension are stood in for by a schema of the same
// names in the test database, so the check is run against the answers it must read: no extension at all, a group on an older version, a group that cannot be asked, all current.
func TestIntegrationShardVersionFinding(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	note, err := c.o.shardVersionFinding(ctx, "shop", needCut)
	if err != nil || note == nil || note.Code != string(problem.ExtensionVersionRequired) || !strings.Contains(note.Detail, "(not installed)") || !strings.Contains(note.Detail, "0.11") {
		t.Fatalf("no extension: %+v %v", note, err)
	}
	d := c.in[11].Connect(t, "shop")
	defer func() { _ = d.Close(ctx) }()
	exec1(t, d, `CREATE SCHEMA kingres`)
	exec1(t, d, `CREATE TABLE kingres.stub_versions (node_id int, group_id int, version text)`)
	exec1(t, d, `CREATE FUNCTION kingres.node_extension_versions() RETURNS TABLE (node_id int, group_id int, version text) LANGUAGE sql AS 'SELECT node_id, group_id, version FROM kingres.stub_versions'`)
	// the extension has the version function and not the cut: it is older
	if note, err = c.o.shardVersionFinding(ctx, "shop", needCut); err != nil || note == nil || note.Code != string(problem.ExtensionVersionRequired) {
		t.Fatalf("the cut is missing: %+v %v", note, err)
	}
	exec1(t, d, `CREATE FUNCTION kingres.copy_table_cut(a regclass, b regclass, n int DEFAULT 3) RETURNS TABLE (node_id int, group_id int, rows_copied bigint) LANGUAGE sql AS 'SELECT 1, 0, 0::bigint WHERE false'`)
	exec1(t, d, `INSERT INTO kingres.stub_versions VALUES (1, 0, '0.11'), (2, 1, '0.11'), (3, 2, '0.12')`)
	if note, err = c.o.shardVersionFinding(ctx, "shop", needCut); err != nil || note != nil {
		t.Fatalf("every group is current: %+v %v", note, err)
	}
	// the going back of a reference or a distributed table needs the lock function: another function, the same versions
	if note, err = c.o.shardVersionFinding(ctx, "shop", needLock); err != nil || note == nil || note.Code != string(problem.ExtensionVersionRequired) || !strings.Contains(note.Detail, "going back to a snapshot of a reference or a distributed table") {
		t.Fatalf("the lock function is missing: %+v %v", note, err)
	}
	exec1(t, d, `CREATE FUNCTION kingres.lock_table_everywhere(a regclass, w int DEFAULT 200) RETURNS void LANGUAGE sql AS 'SELECT 1'`)
	if note, err = c.o.shardVersionFinding(ctx, "shop", needLock); err != nil || note != nil {
		t.Fatalf("the lock function is there and every group is current: %+v %v", note, err)
	}
	exec1(t, d, `UPDATE kingres.stub_versions SET version = '0.10' WHERE node_id = 2`)
	if note, err = c.o.shardVersionFinding(ctx, "shop", needCut); err != nil || note == nil || !strings.Contains(note.Detail, "group 1 (node 2) runs kingres_shard 0.10") || strings.Contains(note.Detail, "node 1") {
		t.Fatalf("an older group is named: %+v %v", note, err)
	}
	exec1(t, d, `UPDATE kingres.stub_versions SET version = NULL WHERE node_id = 3`)
	if note, err = c.o.shardVersionFinding(ctx, "shop", needCut); err != nil || note == nil || !strings.Contains(note.Detail, "group 2 (node 3) could not be asked") || !strings.Contains(note.Detail, "group 1 (node 2)") {
		t.Fatalf("a group that cannot be asked is named with the old one: %+v %v", note, err)
	}
}

// A partitioned table has no storage of its own: its size in the facts is the size of its leaves, and the facts say whether its partitions are partitioned again.
func TestIntegrationTableFactsOfPartitionedTable(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	d := c.in[11].Connect(t, "shop")
	defer func() { _ = d.Close(ctx) }()
	exec1(t, d, `CREATE TABLE events (id int, at date) PARTITION BY RANGE (at)`)
	exec1(t, d, `CREATE TABLE events_a PARTITION OF events FOR VALUES FROM ('2026-01-01') TO ('2026-07-01')`)
	exec1(t, d, `CREATE TABLE events_b PARTITION OF events FOR VALUES FROM ('2026-07-01') TO ('2027-01-01') PARTITION BY HASH (id)`)
	exec1(t, d, `CREATE TABLE events_b0 PARTITION OF events_b FOR VALUES WITH (MODULUS 1, REMAINDER 0)`)
	exec1(t, d, `INSERT INTO events SELECT g, '2026-02-01' FROM generate_series(1, 2000) g`)
	var f tsFacts
	if err := c.o.asServiceRO(ctx, "shop", func(tx pgx.Tx) error {
		var err error
		f, err = readTableFacts(ctx, tx, "public", "events")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if f.Kind != "p" || f.Total <= 0 || f.Heap <= 0 || !f.Nested || !f.partitionedOrdinary() || f.clusterUnverified() || f.planClass("public") != tsClassOrdinary || f.layout() != "partitioned" {
		t.Fatalf("the facts: %+v", f)
	}
	// partitioned again by the user, on one node: still the class ordinary (step 14); only a distributed table with nested partitions waits for T18
	if got := f.refusals("public", "events"); len(got) != 0 {
		t.Fatalf("the refusal: %v", got)
	}
}
