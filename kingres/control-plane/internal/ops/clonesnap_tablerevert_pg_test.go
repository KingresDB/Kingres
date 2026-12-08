// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Going back to a snapshot of a table, against a real instance of PostgreSQL 18 or 19 (design 15, tests T17 and T31 as far as one node allows): the ordinary class.

func (c *snapCluster) goBackTable(table string, id int64, confirm string, keep *bool, ack ...string) (task.Task, error) {
	c.t.Helper()
	tk, err := c.o.RevertTableToSnapshot(context.Background(), clonesnap.TableGoBackRequest{Database: "shop", Schema: "public", Table: table, Snapshot: id, Confirm: confirm, KeepBefore: keep, Acknowledge: ack}, "su2")
	if err != nil {
		return task.Task{}, err
	}
	got := c.wait(tk.ID)
	c.o.wg.Wait()
	return got, nil
}

// snapshotOf takes a snapshot of a table of shop and returns its id.
func (c *snapCluster) snapshotOf(table, label string) int64 {
	c.t.Helper()
	tk, err := c.o.CreateTableSnapshot(context.Background(), clonesnap.TableSnapshotRequest{Database: "shop", Schema: "public", Table: table, Label: label}, "su2")
	if err != nil {
		c.t.Fatal(err)
	}
	if got := c.wait(tk.ID); got.State != task.Done {
		c.t.Fatalf("the snapshot of %s: %s %+v", table, got.State, got.Error)
	}
	c.o.wg.Wait()
	var in tableSnapInput
	if err := json.Unmarshal(tk.Input, &in); err != nil {
		c.t.Fatal(err)
	}
	return in.Snapshot
}

func (c *snapCluster) sumOf(d *pgx.Conn, table string) (n, sum int) {
	c.t.Helper()
	if err := d.QueryRow(context.Background(), `SELECT count(*), coalesce(sum(id), 0) FROM `+table).Scan(&n, &sum); err != nil {
		c.t.Fatal(err)
	}
	return n, sum
}

func failedCode(tk task.Task) string {
	if tk.Error == nil {
		return ""
	}
	return tk.Error.Code
}

// The table is emptied and filled again from the snapshot, in one transaction: the rows are the snapshot's (a generated column is computed again), the state before is kept as a
// snapshot that never expires, the table object, its index, its default and its grants are the ones it had, the lock is held while the reload runs and it is released after.
func TestIntegrationTableGoBack(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableTableSnapshots(nil)
	c.makeOrders(500)
	d := c.in[11].Connect(t, "shop")
	sys := c.in[11].Connect(t, sysdb.Database)
	id := c.snapshotOf("orders", "monday")
	wantN, wantSum := c.sumOf(d, "orders")
	var oid0 uint32
	if err := d.QueryRow(ctx, `SELECT 'public.orders'::regclass::oid`).Scan(&oid0); err != nil {
		t.Fatal(err)
	}

	// The table changes: rows deleted, added and changed.
	exec1(t, d, `DELETE FROM orders WHERE id <= 200`)
	exec1(t, d, `INSERT INTO orders (id, note) SELECT g, 'new' FROM generate_series(1001, 1050) g`)
	exec1(t, d, `UPDATE orders SET note = 'changed' WHERE id > 400 AND id <= 450`)
	changedN, changedSum := c.sumOf(d, "orders")

	// The plan: the lock, the kept state and what is lost; nothing is written.
	plan, err := c.o.TableSnapshotGoBackPlan(ctx, "shop", "public", "orders", id, true)
	if err != nil || len(plan.Refusals) != 0 || plan.Lock.Scope != "local" || !plan.KeepBefore.Enabled || plan.KeepBefore.ExtraSnapshots != 1 || plan.KeepBefore.ExtraBytes <= 0 ||
		plan.SnapshotRows == nil || *plan.SnapshotRows != int64(wantN) || len(plan.Lost) < 4 || plan.Lock.MaxHoldSeconds != 600 || plan.Lock.WaitSeconds != 30 || !plan.Snapshot.CanGoBack {
		t.Fatalf("the plan: %+v %v", plan, err)
	}
	if !strings.Contains(strings.Join(plan.Lost, " "), "since the snapshot was taken") || !strings.Contains(strings.Join(plan.Lost, " "), "before going back to #"+strconv.FormatInt(id, 10)) {
		t.Errorf("what is lost: %v", plan.Lost)
	}
	if p2, err := c.o.TableSnapshotGoBackPlan(ctx, "shop", "public", "orders", id, false); err != nil || p2.KeepBefore.Enabled || p2.KeepBefore.ExtraSnapshots != 0 || !strings.Contains(strings.Join(p2.Lost, " "), "not kept") {
		t.Errorf("the plan without the kept state: %+v %v", p2, err)
	}
	if n, _ := c.sumOf(d, "orders"); n != changedN {
		t.Fatalf("the plan changed the table: %d", n)
	}

	// The lock is held while the reload runs: a reader waits, and gives up on a short lock_timeout (the hook runs inside the transaction, after the lock).
	var mu sync.Mutex
	var probe error
	probed := false
	c.o.reloadHook = func(stage string) {
		if stage != "locked" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		r := c.in[11].Connect(t, "shop")
		defer func() { _ = r.Close(ctx) }()
		exec1(t, r, `SET lock_timeout = '300ms'`)
		var n int
		probe = r.QueryRow(ctx, `SELECT count(*) FROM orders`).Scan(&n)
		probed = true
	}
	tk, err := c.goBackTable("orders", id, "public.orders", nil)
	c.o.reloadHook = nil
	if err != nil || tk.State != task.Done {
		t.Fatalf("the going back: %v %+v", err, tk)
	}
	var pe *pgconn.PgError
	if !probed || !errors.As(probe, &pe) || pe.Code != "55P03" {
		t.Errorf("a reader was not kept out by the lock: probed %v, %v", probed, probe)
	}

	// The rows are the snapshot's.
	if n, sum := c.sumOf(d, "orders"); n != wantN || sum != wantSum {
		t.Errorf("the table holds %d rows, sum %d; the snapshot has %d, %d", n, sum, wantN, wantSum)
	}
	var total, wrongTotal int
	if err := d.QueryRow(ctx, `SELECT coalesce(sum(total), 0), count(*) FILTER (WHERE total <> id * 2) FROM orders`).Scan(&total, &wrongTotal); err != nil || wrongTotal != 0 || total != wantSum*2 {
		t.Errorf("the generated column is computed again: %d %d %v", total, wrongTotal, err)
	}
	var oid1 uint32
	var hasIdx, hasDefault, granted bool
	if err := d.QueryRow(ctx, `SELECT 'public.orders'::regclass::oid, to_regclass('orders_note') IS NOT NULL, EXISTS (SELECT 1 FROM pg_attrdef WHERE adrelid = 'orders'::regclass)`).Scan(&oid1, &hasIdx, &hasDefault); err != nil || oid1 != oid0 || !hasIdx || !hasDefault {
		t.Errorf("the table object is the same: %d %d %v %v %v", oid0, oid1, hasIdx, hasDefault, err)
	}
	if err := d.QueryRow(ctx, `SELECT has_table_privilege('su2', 'orders', 'SELECT')`).Scan(&granted); err != nil || !granted {
		t.Errorf("the grant: %v %v", granted, err)
	}

	// The state before is a snapshot of the table: ready, never expires, the rows that were replaced; the snapshot that was used is untouched and carries the marker.
	list, err := c.o.ListTableSnapshots(ctx, "shop", "public", "orders")
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("the list: %+v %v", list, err)
	}
	kept := list.Items[0]
	if kept.State != "ready" || kept.Label != "before going back to #"+strconv.FormatInt(id, 10) || kept.ExpiresAt != nil || kept.Rows == nil || *kept.Rows != int64(changedN) || kept.Bytes == nil || *kept.Bytes <= 0 || kept.TakenAt == nil || !kept.CanGoBack {
		t.Errorf("the kept state: %+v", kept)
	}
	if n, sum := c.sumOf(d, "kingres_snapshot."+kept.SnapshotTable); n != changedN || sum != changedSum {
		t.Errorf("the kept state holds %d rows, sum %d; the table had %d, %d", n, sum, changedN, changedSum)
	}
	used := list.Items[1]
	var comment string
	if err := d.QueryRow(ctx, `SELECT obj_description(('kingres_snapshot.' || $1)::regclass, 'pg_class')`, used.SnapshotTable).Scan(&comment); err != nil || !strings.Contains(comment, `"reloadedBy":"`) || !strings.Contains(comment, `"takenAt"`) {
		t.Errorf("the marker: %q %v", comment, err)
	}
	if n, sum := c.sumOf(d, "kingres_snapshot."+used.SnapshotTable); n != wantN || sum != wantSum {
		t.Errorf("the snapshot that was used holds %d rows, sum %d", n, sum)
	}
	// The lock is gone: the table takes a write now.
	exec1(t, d, `INSERT INTO orders (id) VALUES (5000)`)

	// Going back to the kept state undoes the going back.
	back, err := c.goBackTable("orders", kept.ID, "public.orders", boolp(false))
	if err != nil || back.State != task.Done {
		t.Fatalf("going back to the kept state: %v %+v", err, back)
	}
	if n, sum := c.sumOf(d, "orders"); n != changedN || sum != changedSum {
		t.Errorf("the kept state brought back %d rows, sum %d; it held %d, %d", n, sum, changedN, changedSum)
	}
	if after, _ := c.o.ListTableSnapshots(ctx, "shop", "public", "orders"); len(after.Items) != 2 {
		t.Errorf("a going back without the kept state makes no snapshot: %d", len(after.Items))
	}
	var rows int
	if err := sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.table_snapshot WHERE state = 'ready'`).Scan(&rows); err != nil || rows != 2 {
		t.Errorf("the registry: %d %v", rows, err)
	}
}

// An identity column that is always generated takes the old values (OVERRIDING SYSTEM VALUE) and its sequence is not rewound: the next value stays above every value that was used.
func TestIntegrationTableGoBackKeepsTheSequenceForward(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableTableSnapshots(nil)
	d := c.in[11].Connect(t, "shop")
	exec1(t, d, `CREATE TABLE tickets (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, v text)`)
	exec1(t, d, `INSERT INTO tickets (v) SELECT 'a' FROM generate_series(1, 10)`)
	id := c.snapshotOf("tickets", "ten")
	exec1(t, d, `INSERT INTO tickets (v) SELECT 'b' FROM generate_series(1, 5)`)
	tk, err := c.goBackTable("tickets", id, "public.tickets", boolp(false))
	if err != nil || tk.State != task.Done {
		t.Fatalf("the going back: %v %+v", err, tk)
	}
	if n, sum := c.sumOf(d, "tickets"); n != 10 || sum != 55 {
		t.Errorf("the rows: %d %d", n, sum)
	}
	var next int
	if err := d.QueryRow(ctx, `INSERT INTO tickets (v) VALUES ('c') RETURNING id`).Scan(&next); err != nil || next != 16 {
		t.Errorf("the sequence was rewound or reset: the next id is %d (%v), want 16", next, err)
	}
}

// Every refusal of 15.2, each by itself, and nothing is made for a refusal: no row, no table, no task.
func TestIntegrationTableGoBackRefusals(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	d := c.in[11].Connect(t, "shop")
	sys := c.in[11].Connect(t, sysdb.Database)
	c.makeOrders(50)
	exec1(t, d, `CREATE TABLE refs (id int PRIMARY KEY, note text)`)
	exec1(t, d, `INSERT INTO refs SELECT g, 'x' FROM generate_series(1, 5) g`)
	exec1(t, d, `CREATE TABLE audited (id int PRIMARY KEY)`)
	exec1(t, d, `INSERT INTO audited SELECT g FROM generate_series(1, 5) g`)

	// Off by default.
	if _, err := o.TableSnapshotGoBackPlan(ctx, "shop", "public", "orders", 1, true); problemCode(err) != problem.CloneSnapshotDisabled {
		t.Errorf("the plan with the part off: %v", err)
	}
	c.enableTableSnapshots(func(u *clonesnap.TableSnapshotsUpdate) { u.MaxPerTable = intp(2) })
	idOrders, idRefs, idAudited := c.snapshotOf("orders", "o"), c.snapshotOf("refs", "r"), c.snapshotOf("audited", "a")
	ask := func(table string, id int64, confirm string, keep *bool, ack ...string) error {
		_, err := o.RevertTableToSnapshot(ctx, clonesnap.TableGoBackRequest{Database: "shop", Schema: "public", Table: table, Snapshot: id, Confirm: confirm, KeepBefore: keep, Acknowledge: ack}, "su2")
		return err
	}
	count := func() int {
		var n int
		if err := sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.table_snapshot`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()

	if err := ask("orders", 9999, "public.orders", nil); problemCode(err) != problem.NotFound {
		t.Errorf("a snapshot that does not exist: %v", err)
	}
	if err := ask("orders", idRefs, "public.orders", nil); problemCode(err) != problem.NotFound {
		t.Errorf("a snapshot of another table: %v", err)
	}
	if _, err := o.RevertTableToSnapshot(ctx, clonesnap.TableGoBackRequest{Database: "nodb", Schema: "public", Table: "orders", Snapshot: idOrders, Confirm: "public.orders"}, "su2"); problemCode(err) != problem.NotFound {
		t.Errorf("a database that does not exist: %v", err)
	}
	if err := ask("orders", idOrders, "orders", nil); problemCode(err) != problem.ValidationFailed {
		t.Errorf("a confirmation that is not schema.table: %v", err)
	}
	if err := ask("orders", idOrders, "public.orders", nil, "everything"); problemCode(err) != problem.ValidationFailed {
		t.Errorf("an acknowledgement that does not exist: %v", err)
	}
	// A role that cannot change the table.
	if _, err := o.RevertTableToSnapshot(ctx, clonesnap.TableGoBackRequest{Database: "shop", Schema: "public", Table: "orders", Snapshot: idOrders, Confirm: "public.orders"}, "app"); problemCode(err) != problem.Forbidden {
		t.Errorf("a role that cannot change the table: %v", err)
	}
	// The limit of the count: the kept state is a snapshot too.
	exec1(t, d, `CREATE TABLE tight (id int)`)
	t1, t2 := c.snapshotOf("tight", "1"), c.snapshotOf("tight", "2")
	if err := ask("tight", t2, "public.tight", nil); problemCode(err) != problem.SnapshotLimit {
		t.Errorf("the kept state over maxPerTable: %v", err)
	}
	if p, err := o.TableSnapshotGoBackPlan(ctx, "shop", "public", "tight", t1, true); err != nil || len(p.Refusals) == 0 || p.Refusals[0].Code != "snapshot_limit" || p.Snapshot.CanGoBack {
		t.Errorf("the plan says the same: %+v %v", p, err)
	}
	if tk, err := c.goBackTable("tight", t1, "public.tight", boolp(false)); err != nil || tk.State != task.Done {
		t.Errorf("without the kept state the limit does not apply: %v %+v", err, tk)
	}

	// A foreign key that points to the table: PostgreSQL does not truncate it.
	exec1(t, d, `CREATE TABLE child (id int, ref int REFERENCES refs (id))`)
	if err := ask("refs", idRefs, "public.refs", nil); problemCode(err) != problem.TableReferenced {
		t.Errorf("a table that a foreign key points to: %v", err)
	} else if p, _ := o.TableSnapshotGoBackPlan(ctx, "shop", "public", "refs", idRefs, true); len(p.Refusals) == 0 || !strings.Contains(p.Refusals[0].Detail, "public.child") {
		t.Errorf("the plan names the table that points: %+v", p.Refusals)
	}
	exec1(t, d, `DROP TABLE child`)
	// A trigger: the reload runs as the service role.
	exec1(t, d, `CREATE FUNCTION noop() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END'`)
	exec1(t, d, `CREATE TRIGGER t_noop BEFORE INSERT ON audited FOR EACH ROW EXECUTE FUNCTION noop()`)
	if err := ask("audited", idAudited, "public.audited", nil); problemCode(err) != problem.TableHasCode {
		t.Errorf("a trigger: %v", err)
	}
	exec1(t, d, `DROP TRIGGER t_noop ON audited`)
	// A column that was added, retyped or dropped.
	exec1(t, d, `ALTER TABLE audited ADD COLUMN extra int`)
	if err := ask("audited", idAudited, "public.audited", nil); problemCode(err) != problem.TableChanged {
		t.Errorf("a column that was added: %v", err)
	} else if p, _ := o.TableSnapshotGoBackPlan(ctx, "shop", "public", "audited", idAudited, true); len(p.Refusals) == 0 || !strings.Contains(p.Refusals[0].Detail, "added column extra") || p.Snapshot.State != "sourceChanged" || p.Snapshot.CanGoBack {
		t.Errorf("the plan names the column: %+v", p)
	}
	exec1(t, d, `ALTER TABLE audited DROP COLUMN extra`)
	// A table that was made again with the same columns needs the acknowledgement.
	exec1(t, d, `DROP TABLE refs`)
	if err := ask("refs", idRefs, "public.refs", nil); problemCode(err) != problem.TableChanged {
		t.Errorf("a table that is gone: %v", err)
	}
	exec1(t, d, `CREATE TABLE refs (id int PRIMARY KEY, note text)`)
	if err := ask("refs", idRefs, "public.refs", nil); problemCode(err) != problem.TableChanged {
		t.Errorf("a table that was made again: %v", err)
	}
	if tk, err := c.goBackTable("refs", idRefs, "public.refs", boolp(false), "tableReplaced"); err != nil || tk.State != task.Done {
		t.Fatalf("a table that was made again, acknowledged: %v %+v", err, tk)
	}
	if n, _ := c.sumOf(d, "refs"); n != 5 {
		t.Errorf("the table that was made again has %d rows", n)
	}
	// A table over the hold limit at the assumed speed (the speed is turned down to see it) is refused, with the way out.
	o.reloadRateOverride = 1
	if err := ask("audited", idAudited, "public.audited", boolp(false)); problemCode(err) != problem.SnapshotLimit {
		t.Errorf("a table over maxLockHoldSeconds: %v", err)
	}
	o.reloadRateOverride = 0
	// A closed database.
	if ok, err := o.writeClosure(ctx, closureRecord{Database: "shop", Task: 99, Reason: clonesnap.ReasonClone, Nonce: "ffffffffffff", DeadlineAt: time.Now().Add(time.Hour), FP: clonesnap.Fingerprint{Term: 4}}); err != nil || !ok {
		t.Fatalf("the record: %v %v", ok, err)
	}
	if err := ask("orders", idOrders, "public.orders", nil); problemCode(err) != problem.DatabaseClosed {
		t.Errorf("a closed database: %v", err)
	}
	if err := o.deleteClosure(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	// What was refused made nothing: only the kept copy of the one going back that was started (it was started with keepBefore false, so none).
	if got := count(); got != before+2 {
		t.Errorf("the registry has %d rows, %d before and the two snapshots of tight: a refusal made rows", got, before)
	}
	var tables int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'kingres_snapshot' AND c.relkind = 'r'`).Scan(&tables); err != nil || tables != before+2 {
		t.Errorf("the schema of the snapshots has %d tables: %v", tables, err)
	}
}

// A reload that cannot fit the table, a hold that runs out, a lock that is not got, a tampered count: each leaves the table as it was, and the table of the kept state is gone
// with its row.
func TestIntegrationTableGoBackRollsBack(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	d := c.in[11].Connect(t, "shop")
	sys := c.in[11].Connect(t, sysdb.Database)
	c.enableTableSnapshots(func(u *clonesnap.TableSnapshotsUpdate) {
		u.LockWaitSeconds = intp(1)
		u.MaxLockHoldSeconds = intp(5)
		u.MaxPerTable = intp(10)
	})
	exec1(t, d, `CREATE TABLE customers (id int PRIMARY KEY)`)
	exec1(t, d, `INSERT INTO customers SELECT g FROM generate_series(1, 10) g`)
	exec1(t, d, `CREATE TABLE sales (id int PRIMARY KEY, customer int REFERENCES customers (id))`)
	exec1(t, d, `INSERT INTO sales SELECT g, g FROM generate_series(1, 10) g`)
	id := c.snapshotOf("sales", "ten")
	exec1(t, d, `DELETE FROM sales WHERE id > 5`)
	exec1(t, d, `DELETE FROM customers WHERE id > 5`)
	beforeN, beforeSum := c.sumOf(d, "sales")
	untouched := func(why string) {
		t.Helper()
		if n, sum := c.sumOf(d, "sales"); n != beforeN || sum != beforeSum {
			t.Errorf("%s: the table was changed: %d rows, sum %d; it had %d, %d", why, n, sum, beforeN, beforeSum)
		}
		var tables, rows int
		if err := d.QueryRow(ctx, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'kingres_snapshot' AND c.relkind = 'r'`).Scan(&tables); err != nil || tables != 1 {
			t.Errorf("%s: the schema of the snapshots has %d tables (%v): the kept copy is left", why, tables, err)
		}
		if err := sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.table_snapshot`).Scan(&rows); err != nil || rows != 1 {
			t.Errorf("%s: the registry has %d rows (%v)", why, rows, err)
		}
		var comment string
		if err := d.QueryRow(ctx, `SELECT obj_description(('kingres_snapshot.' || (SELECT snapshot_table FROM kingres_cp.table_snapshot LIMIT 1))::regclass, 'pg_class')`).Scan(&comment); err == nil && strings.Contains(comment, "reloadedBy") {
			t.Errorf("%s: the marker of a reload that did not commit", why)
		}
	}
	// The old rows violate a key against the rows that exist now: the TRUNCATE is rolled back with everything else.
	tk, err := c.goBackTable("sales", id, "public.sales", nil)
	if err != nil || tk.State != task.Failed || failedCode(tk) != string(problem.RestoreViolatesConstraints) {
		t.Fatalf("the rows do not fit: %v %+v", err, tk)
	}
	untouched("a key that the old rows violate")
	exec1(t, d, `INSERT INTO customers SELECT g FROM generate_series(6, 10) g`)

	// The hold runs out: a hook that keeps the lock longer than the limit.
	o.reloadHook = func(stage string) {
		if stage == "locked" {
			time.Sleep(6 * time.Second)
		}
	}
	tk, err = c.goBackTable("sales", id, "public.sales", nil)
	o.reloadHook = nil
	if err != nil || tk.State != task.Failed || failedCode(tk) != string(problem.Unprocessable) || tk.Error == nil || !strings.Contains(tk.Error.Message, "maxLockHoldSeconds") || tk.Error.Retryable {
		t.Fatalf("the hold ran out: %v %+v", err, tk)
	}
	untouched("a hold that ran out")

	// The lock is not got: another session reads the table and does not let go (lockWaitSeconds is one second).
	holder := c.in[11].Connect(t, "shop")
	exec1(t, holder, `BEGIN`)
	exec1(t, holder, `SELECT count(*) FROM sales`)
	tk, err = c.goBackTable("sales", id, "public.sales", nil)
	if err != nil || tk.State != task.Failed || failedCode(tk) != string(problem.SourceBusy) || !strings.Contains(tk.Error.Message, "lockWaitSeconds") {
		t.Fatalf("the lock was not got: %v %+v", err, tk)
	}
	untouched("a lock that was not got")
	// A holder that lets go in time: the task tries again and succeeds.
	c.enableTableSnapshots(func(u *clonesnap.TableSnapshotsUpdate) { u.LockWaitSeconds = intp(20) })
	go func() {
		time.Sleep(1500 * time.Millisecond)
		_, _ = holder.Exec(ctx, `COMMIT`)
	}()
	tk, err = c.goBackTable("sales", id, "public.sales", boolp(false))
	if err != nil || tk.State != task.Done {
		t.Fatalf("the lock was got on a later try: %v %+v", err, tk)
	}
	if n, sum := c.sumOf(d, "sales"); n != 10 || sum != 55 {
		t.Errorf("the reload: %d rows, sum %d", n, sum)
	}
	_ = holder.Close(ctx)

	// A snapshot whose recorded rows are not the rows it holds (tampered): the check of the count inside the transaction rolls it back.
	exec1(t, d, `DELETE FROM sales WHERE id > 7`)
	exec1(t, sys, `UPDATE kingres_cp.table_snapshot SET rows_total = rows_total + 1 WHERE id = $1`, id)
	n0, sum0 := c.sumOf(d, "sales")
	tk, err = c.goBackTable("sales", id, "public.sales", nil)
	if err != nil || tk.State != task.Failed || failedCode(tk) != string(problem.RestoreCountMismatch) {
		t.Fatalf("a snapshot whose count is not its rows: %v %+v", err, tk)
	}
	if n, sum := c.sumOf(d, "sales"); n != n0 || sum != sum0 {
		t.Errorf("the table was changed by a reload that was rolled back: %d %d", n, sum)
	}
	var left int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'kingres_snapshot' AND c.relkind = 'r'`).Scan(&left); err != nil || left != 1 {
		t.Errorf("the kept copy of the failed going back is left: %d %v", left, err)
	}
}

// The marker settles a reload that lost its leader: a second run of the transaction with the same id finds the marker after the lock and changes nothing, and the task of a going
// back that failed after the commit keeps the kept state.
func TestIntegrationTableGoBackMarkerSettlesARepeatedReload(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	c.enableTableSnapshots(nil)
	c.makeOrders(30)
	d := c.in[11].Connect(t, "shop")
	id := c.snapshotOf("orders", "thirty")
	exec1(t, d, `DELETE FROM orders WHERE id > 10`)
	tk, err := c.goBackTable("orders", id, "public.orders", nil)
	if err != nil || tk.State != task.Done {
		t.Fatalf("the going back: %v %+v", err, tk)
	}
	in, err := o.trInputOfTask(tk)
	if err != nil {
		t.Fatal(err)
	}
	row, err := o.trSnapshotRow(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := o.Service.ServiceConn(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	cols, err := readColumns(ctx, conn, "public", "orders")
	if err != nil {
		t.Fatal(err)
	}
	exec1(t, d, `INSERT INTO orders (id) VALUES (777)`)
	s, _ := o.CloneSnapshotSettings(ctx)
	done, err := o.reloadOnce(ctx, conn, in, row, buildReloadSQL(in, row.SnapshotTable, cols), s)
	if err != nil || !done {
		t.Fatalf("a repeated reload with the same id: done %v, %v", done, err)
	}
	if n, _ := c.sumOf(d, "orders"); n != 31 {
		t.Errorf("the repeated reload changed the table: %d rows, want 31 (the 30 and the 777)", n)
	}
	// A reload with another id is a new going back and does reload.
	in2 := in
	in2.ReloadID = "aaaaaaaaaaaa"
	in2.KeepBefore = false
	if done, err = o.reloadOnce(ctx, conn, in2, row, buildReloadSQL(in2, row.SnapshotTable, cols), s); err != nil || done {
		t.Fatalf("a reload with a new id: done %v, %v", done, err)
	}
	if n, _ := c.sumOf(d, "orders"); n != 30 {
		t.Errorf("the new reload: %d rows", n)
	}

	// The hook of failure: a task that failed after its commit (the mark is set) keeps the kept state and records it, one that did not commit drops it with its row.
	sys := c.in[11].Connect(t, sysdb.Database)
	stateOf := func() string {
		var state string
		if err := sys.QueryRow(ctx, `SELECT coalesce((SELECT state FROM kingres_cp.table_snapshot WHERE id = $1), 'gone')`, in.Before).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	exec1(t, sys, `UPDATE kingres_cp.table_snapshot SET state = 'creating', taken_at = NULL WHERE id = $1`, in.Before)
	tk.Mark = trReloadMark(in)
	o.trOnFail(ctx, tk)
	if got := stateOf(); got != "ready" {
		t.Errorf("the kept state of a going back that committed: %q", got)
	}
	exec1(t, sys, `UPDATE kingres_cp.table_snapshot SET state = 'creating' WHERE id = $1`, in.Before)
	tk.Mark = ""
	o.trOnFail(ctx, tk) // the marker in the comment is another reload's, so this one did not commit
	if got := stateOf(); got != "gone" {
		t.Errorf("the kept state of a going back that did not commit: %q", got)
	}
	var there bool
	if err := d.QueryRow(ctx, `SELECT to_regclass('kingres_snapshot.' || $1) IS NOT NULL`, tableSnapshotName(in.Before, in.BeforeNonce)).Scan(&there); err != nil || there {
		t.Errorf("the table of the kept state is left: %v %v", there, err)
	}
}

// A table with a classic inheritance child, or a child itself, is refused by the plan of a snapshot, by the request, and by the plan of a going back.
func TestIntegrationTableInheritanceIsRefused(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableTableSnapshots(nil)
	d := c.in[11].Connect(t, "shop")
	exec1(t, d, `CREATE TABLE inh_late (id int)`)
	exec1(t, d, `INSERT INTO inh_late SELECT g FROM generate_series(1, 5) g`)
	id := c.snapshotOf("inh_late", "before the child")
	exec1(t, d, `CREATE TABLE inh_p (id int)`)
	exec1(t, d, `CREATE TABLE inh_c (extra int) INHERITS (inh_p)`)
	exec1(t, d, `CREATE TABLE inh_late_c (extra int) INHERITS (inh_late)`)
	for _, name := range []string{"inh_p", "inh_c", "inh_late"} {
		p, err := c.o.TableSnapshotPlan(ctx, "shop", "public", name)
		if err != nil || len(p.Refusals) != 1 || p.Refusals[0].Code != string(problem.TableNotSupported) || !strings.Contains(p.Refusals[0].Detail, "inheritance") {
			t.Errorf("the plan of %s: %+v %v", name, p, err)
		}
		if _, err := c.o.CreateTableSnapshot(ctx, clonesnap.TableSnapshotRequest{Database: "shop", Schema: "public", Table: name}, "su2"); problemCode(err) != problem.TableNotSupported {
			t.Errorf("the request for %s: %v", name, err)
		}
	}
	// a snapshot taken before the child came is not gone back to: the TRUNCATE would empty the child
	g, err := c.o.TableSnapshotGoBackPlan(ctx, "shop", "public", "inh_late", id, false)
	if err != nil || len(g.Refusals) == 0 || g.Refusals[0].Code != string(problem.TableNotSupported) || g.Snapshot.CanGoBack {
		t.Errorf("the going back plan: %+v %v", g, err)
	}
	if _, err := c.goBackTable("inh_late", id, "public.inh_late", boolp(false)); problemCode(err) != problem.TableNotSupported {
		t.Errorf("the going back request: %v", err)
	}
}

// A column that is added between the reading of the columns and the lock stops the going back with the table as it was.
func TestIntegrationTableGoBackSeesAColumnAddedBeforeTheLock(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableTableSnapshots(nil)
	c.makeOrders(20)
	d := c.in[11].Connect(t, "shop")
	id := c.snapshotOf("orders", "w")
	exec1(t, d, `DELETE FROM orders WHERE id > 5`)
	c.o.reloadHook = func(stage string) {
		if stage == "beforeLock" {
			r := c.in[11].Connect(t, "shop")
			defer func() { _ = r.Close(ctx) }()
			exec1(t, r, `ALTER TABLE orders ADD COLUMN late int`)
		}
	}
	tk, err := c.goBackTable("orders", id, "public.orders", boolp(false))
	c.o.reloadHook = nil
	if err != nil || tk.State != task.Failed || failedCode(tk) != string(problem.TableChanged) || !strings.Contains(tk.Error.Message, "added column late") {
		t.Fatalf("the going back: %v %+v", err, tk.Error)
	}
	if n, _ := c.sumOf(d, "orders"); n != 5 {
		t.Errorf("the table was changed: %d rows", n)
	}
}

// A going back whose outcome cannot be read leaves the kept state as it is: it may be the only copy of what was replaced.
func TestIntegrationTableGoBackKeepsTheKeptStateWhenTheOutcomeIsUnknown(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	o := c.o
	c.enableTableSnapshots(nil)
	c.makeOrders(10)
	d := c.in[11].Connect(t, "shop")
	sys := c.in[11].Connect(t, sysdb.Database)
	id := c.snapshotOf("orders", "w")
	tk, err := c.goBackTable("orders", id, "public.orders", nil)
	if err != nil || tk.State != task.Done {
		t.Fatalf("the going back: %v %+v", err, tk)
	}
	in, _ := o.trInputOfTask(tk)
	exec1(t, sys, `UPDATE kingres_cp.table_snapshot SET state = 'creating' WHERE id = $1`, in.Before)
	lost := tk
	lost.Mark = ""
	lost.Input = []byte(strings.Replace(string(tk.Input), `"snapshot":`+strconv.FormatInt(in.Snapshot, 10), `"snapshot":99999`, 1))
	o.trOnFail(ctx, lost) // the row of the snapshot cannot be read
	var state string
	var there bool
	if err := sys.QueryRow(ctx, `SELECT coalesce((SELECT state FROM kingres_cp.table_snapshot WHERE id = $1), 'gone')`, in.Before).Scan(&state); err != nil || state != "creating" {
		t.Errorf("the row of the kept state: %q %v", state, err)
	}
	if err := d.QueryRow(ctx, `SELECT to_regclass('kingres_snapshot.' || $1) IS NOT NULL`, tableSnapshotName(in.Before, in.BeforeNonce)).Scan(&there); err != nil || !there {
		t.Errorf("the table of the kept state: %v %v", there, err)
	}
	// The row says what to do, and the administrator can settle it: the task is over, so the delete (confirmed with the label) drops the table and the row.
	snap, err := o.GetTableSnapshot(ctx, "shop", "public", "orders", in.Before)
	if err != nil || snap.State != "creating" || !strings.Contains(snap.Note, "outcome of the going back") || snap.CanGoBack {
		t.Fatalf("the row of the unknown kept state: %+v %v", snap, err)
	}
	del, err := o.DeleteTableSnapshot(ctx, "shop", "public", "orders", in.Before, snap.Label, "su2")
	if err != nil {
		t.Fatalf("the delete of the unknown kept state: %v", err)
	}
	if got := c.wait(del.ID); got.State != task.Done {
		t.Fatalf("the delete: %s %+v", got.State, got.Error)
	}
	o.wg.Wait()
	if err := d.QueryRow(ctx, `SELECT to_regclass('kingres_snapshot.' || $1) IS NOT NULL`, tableSnapshotName(in.Before, in.BeforeNonce)).Scan(&there); err != nil || there {
		t.Errorf("the table of the kept state is left after the delete: %v %v", there, err)
	}
	if _, err := o.GetTableSnapshot(ctx, "shop", "public", "orders", in.Before); problemCode(err) != problem.NotFound {
		t.Errorf("the row is left after the delete: %v", err)
	}
}
