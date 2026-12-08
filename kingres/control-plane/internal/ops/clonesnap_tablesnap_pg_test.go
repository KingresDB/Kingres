// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The snapshots of a table, against a real instance of PostgreSQL 18 or 19 (design 14, test T22 as far as one node allows): the ordinary class.

func (c *snapCluster) enableTableSnapshots(extra func(*clonesnap.TableSnapshotsUpdate)) {
	c.t.Helper()
	u := &clonesnap.TableSnapshotsUpdate{Enabled: boolp(true)}
	if extra != nil {
		extra(u)
	}
	if _, _, err := c.o.UpdateCloneSnapshotSettings(context.Background(), clonesnap.Update{TableSnapshots: u}); err != nil {
		c.t.Fatal(err)
	}
}

// makeOrders makes the table of the tests in shop on the instance of the control plane: a key, a default, a generated column, an index and rows.
func (c *snapCluster) makeOrders(rows int) {
	c.t.Helper()
	d := c.in[11].Connect(c.t, "shop")
	defer func() { _ = d.Close(context.Background()) }()
	exec1(c.t, d, `CREATE TABLE orders (id int PRIMARY KEY, note text DEFAULT 'x' NOT NULL, total int GENERATED ALWAYS AS (id * 2) STORED)`)
	exec1(c.t, d, `CREATE INDEX orders_note ON orders (note)`)
	exec1(c.t, d, `INSERT INTO orders (id) SELECT g FROM generate_series(1, $1::int) g`, rows)
	exec1(c.t, d, `GRANT SELECT ON orders TO su2`)
}

func (c *snapCluster) createTableSnapshot(label string) (task.Task, error) {
	c.t.Helper()
	tk, err := c.o.CreateTableSnapshot(context.Background(), clonesnap.TableSnapshotRequest{Database: "shop", Schema: "public", Table: "orders", Label: label}, "su2")
	if err != nil {
		return task.Task{}, err
	}
	got := c.wait(tk.ID)
	c.o.wg.Wait()
	return got, nil
}

// A snapshot copies the rows into a table of the schema kingres_snapshot that has the columns of the source and nothing else, hides it from everyone but the service role, and
// the source keeps its rows; the list reads the catalog now (sourceChanged, sourceMissing); the label, the note and the date change; the delete drops the table and the row.
func TestIntegrationTableSnapshot(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableTableSnapshots(nil)
	c.makeOrders(500)
	d := c.in[11].Connect(t, "shop")
	sys := c.in[11].Connect(t, sysdb.Database)

	plan, err := c.o.TableSnapshotPlan(ctx, "shop", "public", "orders")
	if err != nil || plan.TableClass != "ordinary" || len(plan.Refusals) != 0 || plan.Cut != "statement" || plan.Bytes <= 0 {
		t.Fatalf("the plan: %+v %v", plan, err)
	}
	tk, err := c.createTableSnapshot("before-import")
	if err != nil || tk.State != task.Done {
		t.Fatalf("the snapshot: %v %+v", err, tk)
	}
	list, err := c.o.ListTableSnapshots(ctx, "shop", "public", "orders")
	if err != nil || len(list.Items) != 1 || list.Limits.Count != 1 {
		t.Fatalf("the list: %+v %v", list, err)
	}
	s := list.Items[0]
	if s.State != "ready" || s.Label != "before-import" || s.TableClass != "ordinary" || s.Rows == nil || *s.Rows != 500 || s.Bytes == nil || *s.Bytes <= 0 || s.TakenAt == nil || s.ExpiresAt != nil || s.TakenBy != "su2" || !s.CanGoBack {
		t.Fatalf("the snapshot: %+v", s)
	}
	snap := `kingres_snapshot.` + s.SnapshotTable
	var n, sum, defaults, constraints, indexes int
	if err := d.QueryRow(ctx, `SELECT count(*), coalesce(sum(total), 0) FROM `+snap).Scan(&n, &sum); err != nil || n != 500 || sum != 500*501 {
		t.Errorf("the rows of the snapshot (the generated column holds its value): %d %d %v", n, sum, err)
	}
	if err := d.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_attrdef WHERE adrelid = $1::regclass), (SELECT count(*) FROM pg_constraint WHERE conrelid = $1::regclass AND contype <> 'n'), (SELECT count(*) FROM pg_index WHERE indrelid = $1::regclass)`, snap).Scan(&defaults, &constraints, &indexes); err != nil || defaults+constraints+indexes != 0 {
		t.Errorf("the snapshot has a default, a constraint (a not null of PostgreSQL 18 is a column property) or an index: %d %d %d %v", defaults, constraints, indexes, err)
	}
	var owner, comment string
	var open bool
	if err := d.QueryRow(ctx, `SELECT pg_get_userbyid(c.relowner), obj_description(c.oid, 'pg_class'), has_schema_privilege('app', 'kingres_snapshot', 'USAGE') OR has_table_privilege('app', c.oid, 'SELECT')
		FROM pg_class c WHERE c.oid = $1::regclass`, snap).Scan(&owner, &comment, &open); err != nil || open || !strings.Contains(comment, `"kingresTableSnapshot":`+strconv.FormatInt(s.ID, 10)) || !strings.Contains(comment, `"takenAt"`) {
		t.Errorf("owner %q open %v comment %q %v", owner, open, comment, err)
	}
	// The source keeps its rows and is not locked: it takes a write now.
	exec1(t, d, `INSERT INTO orders (id) VALUES (1000)`)
	if got := c.countOf(d, "orders"); got != 501 {
		t.Errorf("the source has %d rows", got)
	}
	// The row of the registry.
	var sig string
	var oid uint32
	if err := sys.QueryRow(ctx, `SELECT signature, bound_table_oid::oid FROM kingres_cp.table_snapshot WHERE id = $1`, s.ID).Scan(&sig, &oid); err != nil || len(sig) != 32 || oid == 0 {
		t.Errorf("the registry row: %q %d %v", sig, oid, err)
	}

	// The state is read from the catalog: another column, and then no table.
	exec1(t, d, `ALTER TABLE orders ADD COLUMN extra int`)
	if got, _ := c.o.GetTableSnapshot(ctx, "shop", "public", "orders", s.ID); got.State != "sourceChanged" {
		t.Errorf("a column was added: %q", got.State)
	}
	exec1(t, d, `ALTER TABLE orders DROP COLUMN extra`)
	exec1(t, d, `ALTER TABLE orders RENAME TO orders_old`)
	if got, _ := c.o.GetTableSnapshot(ctx, "shop", "public", "orders", s.ID); got.State != "sourceMissing" {
		t.Errorf("the table was renamed: %q", got.State)
	}
	exec1(t, d, `ALTER TABLE orders_old RENAME TO orders`)
	if got, _ := c.o.GetTableSnapshot(ctx, "shop", "public", "orders", s.ID); got.State != "sourceChanged" {
		// the dropped column leaves the signature as it was; only the table that came back is judged by its oid, which is the same
		if got.State != "ready" {
			t.Errorf("the table is back as it was: %q", got.State)
		}
	}

	// The change: the label, the note and the date; absent and null apart.
	exp := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	lbl := "renamed"
	u, err := c.o.UpdateTableSnapshot(ctx, "shop", "public", "orders", s.ID, clonesnap.SnapshotUpdate{Label: &lbl, ExpiresSet: true, ExpiresAt: &exp})
	if err != nil || u.Label != "renamed" || u.ExpiresAt == nil {
		t.Fatalf("the update: %+v %v", u, err)
	}
	if u, err = c.o.UpdateTableSnapshot(ctx, "shop", "public", "orders", s.ID, clonesnap.SnapshotUpdate{ExpiresSet: true}); err != nil || u.ExpiresAt != nil || u.Label != "renamed" {
		t.Fatalf("the date is cleared: %+v %v", u, err)
	}
	if _, err := c.o.UpdateTableSnapshot(ctx, "shop", "public", "orders", s.ID, clonesnap.SnapshotUpdate{}); problemCode(err) != problem.ValidationFailed {
		t.Errorf("an empty update: %v", err)
	}
	if _, err := c.o.GetTableSnapshot(ctx, "shop", "public", "other", s.ID); problemCode(err) != problem.NotFound {
		t.Errorf("a snapshot of another table: %v", err)
	}

	// The delete: confirmed, drops the table and the row; allowed with the part off.
	if _, err := c.o.DeleteTableSnapshot(ctx, "shop", "public", "orders", s.ID, "nope", "su2"); problemCode(err) != problem.ValidationFailed {
		t.Errorf("a delete with the wrong confirmation: %v", err)
	}
	if _, _, err := c.o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{TableSnapshots: &clonesnap.TableSnapshotsUpdate{Enabled: boolp(false)}}); err != nil {
		t.Fatal(err)
	}
	del, err := c.o.DeleteTableSnapshot(ctx, "shop", "public", "orders", s.ID, "renamed", "su2")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.wait(del.ID); got.State != task.Done {
		t.Fatalf("the delete: %s %+v", got.State, got.Error)
	}
	c.o.wg.Wait()
	var there bool
	if err := d.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, snap).Scan(&there); err != nil || there {
		t.Errorf("the table of the snapshot is left: %v %v", there, err)
	}
	var rows int
	if err := sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.table_snapshot WHERE database_name = 'shop'`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("the row is left: %d %v", rows, err)
	}
}

func (c *snapCluster) countOf(d *pgx.Conn, table string) int {
	c.t.Helper()
	var n int
	if err := d.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}
