// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The snapshot and the going back of a table that the user partitioned and of a columnar table (design 14.1, step 14), on one node, against a real instance of PostgreSQL 18
// or 19.

func (c *snapCluster) amOf(table string) string {
	c.t.Helper()
	d := c.in[11].Connect(c.t, "shop")
	defer func() { _ = d.Close(context.Background()) }()
	var am string
	if err := d.QueryRow(context.Background(), `SELECT coalesce(a.amname, '') FROM pg_class c LEFT JOIN pg_am a ON a.oid = c.relam WHERE c.oid = $1::regclass`, table).Scan(&am); err != nil {
		c.t.Fatal(err)
	}
	return am
}

// A table partitioned by range: its snapshot is one plain table that holds the rows of every partition, the plan says so, the comment records the partitions, and a going back loads
// the rows through the parent so that each lands in its partition again; the partitions are not touched, a change of the partitions is a warning, and a row for which no partition
// exists stops the going back with the table as it was.
func TestIntegrationTablePartitionedSnapshotAndGoBack(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableTableSnapshots(nil)
	d := c.in[11].Connect(t, "shop")
	for _, q := range []string{
		`CREATE TABLE events (id int, d date NOT NULL, v text) PARTITION BY RANGE (d)`,
		`CREATE TABLE events_1 PARTITION OF events FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`,
		`CREATE TABLE events_2 PARTITION OF events FOR VALUES FROM ('2026-02-01') TO ('2026-03-01')`,
		`CREATE TABLE events_rest PARTITION OF events DEFAULT`,
		`INSERT INTO events SELECT g, DATE '2026-01-01' + (g % 80), 'x' FROM generate_series(1, 300) g`,
		`CREATE TABLE strict_ev (id int, d date NOT NULL) PARTITION BY RANGE (d)`,
		`CREATE TABLE strict_ev_1 PARTITION OF strict_ev FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`,
		`CREATE TABLE strict_ev_2 PARTITION OF strict_ev FOR VALUES FROM ('2026-02-01') TO ('2026-03-01')`,
		`INSERT INTO strict_ev SELECT g, DATE '2026-01-01' + (g % 55) FROM generate_series(1, 100) g`,
	} {
		exec1(t, d, q)
	}
	perPartition := func(table string) string {
		var s string
		if err := d.QueryRow(ctx, `SELECT string_agg(tableoid::regclass::text || '=' || n, ',' ORDER BY tableoid::regclass::text) FROM (SELECT tableoid, count(*) n FROM `+table+` GROUP BY tableoid) x`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	was := perPartition("events")
	plan, err := c.o.TableSnapshotPlan(ctx, "shop", "public", "events")
	if err != nil || plan.TableClass != "ordinary" || plan.Layout != "partitioned" || len(plan.Refusals) != 0 || plan.Bytes <= 0 {
		t.Fatalf("the plan: %+v %v", plan, err)
	}
	id := c.snapshotOf("events", "march")
	list, _ := c.o.ListTableSnapshots(ctx, "shop", "public", "events")
	s := list.Items[0]
	var kind, comment string
	if err := d.QueryRow(ctx, `SELECT c.relkind::text, obj_description(c.oid, 'pg_class') FROM pg_class c WHERE c.oid = ('kingres_snapshot.' || $1)::regclass`, s.SnapshotTable).Scan(&kind, &comment); err != nil || kind != "r" ||
		!strings.Contains(comment, `"layout":"partitioned"`) || !strings.Contains(comment, `"partCount":3`) || !strings.Contains(comment, `"partDigest":"`) {
		t.Errorf("the snapshot is one plain table that records the partitions: %q %q %v", kind, comment, err)
	}
	if n, _ := c.sumOf(d, "kingres_snapshot."+s.SnapshotTable); n != 300 || s.Rows == nil || *s.Rows != 300 {
		t.Errorf("the snapshot holds %d rows (registry %v)", n, s.Rows)
	}

	exec1(t, d, `DELETE FROM events WHERE id <= 150`)
	exec1(t, d, `INSERT INTO events SELECT g, DATE '2026-02-10', 'late' FROM generate_series(1000, 1040) g`)
	tk, err := c.goBackTable("events", id, "public.events", nil)
	if err != nil || tk.State != task.Done {
		t.Fatalf("the going back: %v %+v", err, tk)
	}
	if n, _ := c.sumOf(d, "events"); n != 300 {
		t.Errorf("the table holds %d rows", n)
	}
	if got := perPartition("events"); got != was {
		t.Errorf("the rows went to other partitions: %s, was %s", got, was)
	}
	var parts int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM pg_inherits WHERE inhparent = 'events'::regclass`).Scan(&parts); err != nil || parts != 3 {
		t.Errorf("the partitions were touched: %d %v", parts, err)
	}
	if kept, _ := c.o.ListTableSnapshots(ctx, "shop", "public", "events"); len(kept.Items) != 2 || kept.Items[0].Rows == nil || *kept.Items[0].Rows != 150+41 {
		t.Errorf("the kept state: %+v", kept.Items)
	} else if err := d.QueryRow(ctx, `SELECT obj_description(('kingres_snapshot.' || $1)::regclass, 'pg_class')`, kept.Items[0].SnapshotTable).Scan(&comment); err != nil || !strings.Contains(comment, `"layout":"partitioned"`) {
		t.Errorf("the kept state keeps what the snapshot recorded: %q %v", comment, err)
	}

	// The partitions changed: a warning, and the rows go where they fit now (the default partition takes them).
	exec1(t, d, `ALTER TABLE events DETACH PARTITION events_2`)
	p, err := c.o.TableSnapshotGoBackPlan(ctx, "shop", "public", "events", id, false)
	if err != nil || len(p.Refusals) != 0 || !strings.Contains(strings.Join(p.Warnings, " "), "partitions of the table have changed") {
		t.Errorf("the plan after a detach: %+v %v", p, err)
	}
	exec1(t, d, `ALTER TABLE events ATTACH PARTITION events_2 FOR VALUES FROM ('2026-02-01') TO ('2026-03-01')`)
	if p, _ = c.o.TableSnapshotGoBackPlan(ctx, "shop", "public", "events", id, false); strings.Contains(strings.Join(p.Warnings, " "), "partitions of the table have changed") {
		t.Errorf("the same partitions again are no change: %v", p.Warnings)
	}

	// No partition for a row: the going back stops and the table is as it was.
	sid := c.snapshotOf("strict_ev", "all")
	exec1(t, d, `ALTER TABLE strict_ev DETACH PARTITION strict_ev_2`)
	exec1(t, d, `DROP TABLE strict_ev_2`)
	n0, sum0 := c.sumOf(d, "strict_ev")
	tk, err = c.goBackTable("strict_ev", sid, "public.strict_ev", boolp(false))
	if err != nil || tk.State != task.Failed || failedCode(tk) != string(problem.RestoreViolatesConstraints) || !strings.Contains(tk.Error.Message, "no partition") {
		t.Fatalf("a row without a partition: %v %q", err, tk.Error.Message)
	}
	if n, sum := c.sumOf(d, "strict_ev"); n != n0 || sum != sum0 {
		t.Errorf("the table was changed by a going back that stopped: %d %d, was %d %d", n, sum, n0, sum0)
	}
}

// A columnar table: the snapshot is a columnar table too (LIKE does not carry the access method), and the going back empties the columnar table and fills it again.
func TestIntegrationTableColumnarSnapshotAndGoBack(t *testing.T) {
	c := newSnapCluster(t)
	ctx := context.Background()
	c.enableTableSnapshots(nil)
	d := c.in[11].Connect(t, "shop")
	if _, err := d.Exec(ctx, `CREATE EXTENSION kingres_columnar`); err != nil {
		t.Skipf("kingres_columnar is not available on this instance: %v", err)
	}
	exec1(t, d, `CREATE TABLE facts (id int, v text) USING columnar`)
	exec1(t, d, `INSERT INTO facts SELECT g, 'row ' || g FROM generate_series(1, 2000) g`)
	exec1(t, d, `GRANT SELECT ON facts TO su2`)
	plan, err := c.o.TableSnapshotPlan(ctx, "shop", "public", "facts")
	if err != nil || plan.TableClass != "ordinary" || plan.Layout != "columnar" || len(plan.Refusals) != 0 {
		t.Fatalf("the plan: %+v %v", plan, err)
	}
	id := c.snapshotOf("facts", "wide")
	list, _ := c.o.ListTableSnapshots(ctx, "shop", "public", "facts")
	s := list.Items[0]
	if am := c.amOf("kingres_snapshot." + s.SnapshotTable); am != "columnar" {
		t.Errorf("the snapshot is a %q table", am)
	}
	if n, sum := c.sumOf(d, "kingres_snapshot."+s.SnapshotTable); n != 2000 || sum != 2000*2001/2 || s.Rows == nil || *s.Rows != 2000 {
		t.Errorf("the snapshot holds %d rows, sum %d", n, sum)
	}
	exec1(t, d, `INSERT INTO facts SELECT g, 'more' FROM generate_series(3000, 3500) g`)
	tk, err := c.goBackTable("facts", id, "public.facts", nil)
	if err != nil || tk.State != task.Done {
		t.Fatalf("the going back: %v %+v", err, tk)
	}
	if n, sum := c.sumOf(d, "facts"); n != 2000 || sum != 2000*2001/2 {
		t.Errorf("the table holds %d rows, sum %d", n, sum)
	}
	if am := c.amOf("public.facts"); am != "columnar" {
		t.Errorf("the table is a %q table after the going back", am)
	}
	kept, _ := c.o.ListTableSnapshots(ctx, "shop", "public", "facts")
	if len(kept.Items) != 2 || kept.Items[0].Rows == nil || *kept.Items[0].Rows != 2501 || c.amOf("kingres_snapshot."+kept.Items[0].SnapshotTable) != "columnar" {
		t.Errorf("the kept state: %+v", kept.Items)
	}
}
