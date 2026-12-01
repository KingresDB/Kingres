// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// prepareStructure adds to the source on every instance what a template of an application has and what the emptying must deal with: a foreign key, an identity column, a
// serial, a sequence nobody owns, a partitioned table, a view, a function, a trigger that is not a TRUNCATE trigger, a leftover copy of a move, and a large object.
func prepareStructure(c *cloneCluster) {
	ctx := context.Background()
	for id, in := range c.in {
		d := in.Connect(c.t, "shop")
		exec1(c.t, d, `CREATE TABLE parents (id int PRIMARY KEY)`)
		exec1(c.t, d, `CREATE TABLE kids (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, parent int REFERENCES parents (id), n serial)`)
		exec1(c.t, d, `CREATE SEQUENCE loose_seq START 100`)
		exec1(c.t, d, `CREATE TABLE logs (at int, msg text) PARTITION BY RANGE (at)`)
		exec1(c.t, d, `CREATE TABLE logs_1 PARTITION OF logs FOR VALUES FROM (0) TO (100)`)
		exec1(c.t, d, `CREATE VIEW kid_view AS SELECT id FROM kids`)
		exec1(c.t, d, `CREATE FUNCTION hello() RETURNS text LANGUAGE sql AS $$ SELECT 'hello' $$`)
		exec1(c.t, d, `CREATE FUNCTION noop() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$`)
		exec1(c.t, d, `CREATE TRIGGER kids_insert BEFORE INSERT ON kids FOR EACH ROW EXECUTE FUNCTION noop()`)
		exec1(c.t, d, `CREATE SCHEMA kingres`)
		exec1(c.t, d, `CREATE TABLE kingres.kingres_old_77 AS SELECT g FROM generate_series(1, 50) g`)
		exec1(c.t, d, `INSERT INTO parents SELECT g FROM generate_series(1, 20) g`)
		exec1(c.t, d, `INSERT INTO kids (parent) SELECT (g % 20) + 1 FROM generate_series(1, 40) g`)
		exec1(c.t, d, `INSERT INTO logs SELECT g, 'm' FROM generate_series(1, 30) g`)
		exec1(c.t, d, `SELECT nextval('loose_seq') FROM generate_series(1, 5)`)
		exec1(c.t, d, `SELECT lo_create(0) FROM generate_series(1, 3)`)
		_ = d.Close(ctx)
		_ = id
	}
}

func TestIntegrationCloneStructureOnly(t *testing.T) {
	c := newCloneCluster(t)
	ctx := context.Background()
	prepareStructure(c)
	in := c.input()
	in.Mode = clonesnap.ModeStructure
	tk := c.run(in)
	if tk.State != task.Done {
		t.Fatalf("the structure clone: %s %+v", tk.State, tk.Error)
	}
	for id, inst := range c.in {
		cc, err := superConn(ctx, inst, "shop_clone")
		if err != nil {
			t.Fatalf("instance %d: %v", id, err)
		}
		for _, q := range []string{`SELECT count(*) FROM items`, `SELECT count(*) FROM parents`, `SELECT count(*) FROM kids`, `SELECT count(*) FROM logs`, `SELECT count(*) FROM logs_1`, `SELECT count(*) FROM pg_catalog.pg_largeobject_metadata`} {
			var n int
			if err := cc.QueryRow(ctx, q).Scan(&n); err != nil || n != 0 {
				t.Errorf("instance %d: %s = %d %v", id, q, n, err)
			}
		}
		// The structure is there: the view, the function, the trigger, the partition, the foreign key and the grant.
		var hello string
		if err := cc.QueryRow(ctx, `SELECT hello()`).Scan(&hello); err != nil || hello != "hello" {
			t.Errorf("instance %d: the function: %q %v", id, hello, err)
		}
		var trig, parts, fks int
		_ = cc.QueryRow(ctx, `SELECT count(*) FROM pg_trigger WHERE tgname = 'kids_insert'`).Scan(&trig)
		_ = cc.QueryRow(ctx, `SELECT count(*) FROM pg_inherits WHERE inhparent = 'logs'::regclass`).Scan(&parts)
		_ = cc.QueryRow(ctx, `SELECT count(*) FROM pg_constraint WHERE conrelid = 'kids'::regclass AND contype = 'f'`).Scan(&fks)
		if trig != 1 || parts != 1 || fks != 1 {
			t.Errorf("instance %d: the structure: trigger %d partitions %d foreign keys %d", id, trig, parts, fks)
		}
		// The identity, the serial and the sequence that no column owns start again.
		var idn, ser, loose int
		if _, err := cc.Exec(ctx, `INSERT INTO parents VALUES (1)`); err != nil {
			t.Errorf("instance %d: %v", id, err)
		}
		if err := cc.QueryRow(ctx, `INSERT INTO kids (parent) VALUES (1) RETURNING id, n`).Scan(&idn, &ser); err != nil || idn != 1 || ser != 1 {
			t.Errorf("instance %d: the identity and the serial start again: %d %d %v", id, idn, ser, err)
		}
		if err := cc.QueryRow(ctx, `SELECT nextval('loose_seq')`).Scan(&loose); err != nil || loose != 100 {
			t.Errorf("instance %d: the loose sequence: %d %v", id, loose, err)
		}
		var old int
		_ = cc.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relname = 'kingres_old_77'`).Scan(&old)
		if old != 0 {
			t.Errorf("instance %d: the leftover copy of a move is in the clone", id)
		}
		_ = cc.Close(ctx)
		// The source still has its rows.
		sc := inst.Connect(t, "shop")
		var n int
		if err := sc.QueryRow(ctx, `SELECT count(*) FROM kids`).Scan(&n); err != nil || n != 40 {
			t.Errorf("instance %d: the source lost its rows: %d %v", id, n, err)
		}
		_ = sc.Close(ctx)
	}
	c.noPrivateLeft()
	c.requireOpen("after the structure clone")
}

func TestIntegrationCloneStructureRefusals(t *testing.T) {
	c := newCloneCluster(t)
	ctx := context.Background()
	// A TRUNCATE trigger on a user table refuses the structure clone and the data clone is not affected.
	d := c.in[12].Connect(t, "shop")
	exec1(t, d, `CREATE FUNCTION trunc_noop() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$`)
	exec1(t, d, `CREATE TRIGGER items_truncate BEFORE TRUNCATE ON items FOR EACH STATEMENT EXECUTE FUNCTION trunc_noop()`)
	_ = d.Close(ctx)
	in := c.input()
	in.Mode = clonesnap.ModeStructure
	tk := c.run(in)
	if tk.State != task.Failed || tk.Error == nil || !strings.Contains(tk.Error.Message, "TRUNCATE trigger") || !strings.Contains(tk.Error.Message, "public.items") {
		t.Fatalf("a TRUNCATE trigger: %s %+v", tk.State, tk.Error)
	}
	if tk.Error.Code != string(problem.TruncateTriggerPresent) {
		t.Errorf("the code: %q", tk.Error.Code)
	}
	for id, inst := range c.in {
		sc := inst.Connect(t, "shop")
		var n int
		if err := sc.QueryRow(ctx, `SELECT count(*) FROM items`).Scan(&n); err != nil || n != 100*(id) {
			t.Errorf("instance %d: the source changed: %d %v", id, n, err)
		}
		_ = sc.Close(ctx)
		pc := inst.Connect(t, "postgres")
		if _, _, _, ok := dbRow(t, pc, "shop_clone"); ok {
			t.Errorf("instance %d: a clone was made", id)
		}
	}
	c.noPrivateLeft()
	c.requireOpen("after the refusal")

	// A foreign table refuses it too (a data clone of the same database is fine).
	d = c.in[12].Connect(t, "shop")
	exec1(t, d, `DROP TRIGGER items_truncate ON items`)
	exec1(t, d, `CREATE FOREIGN DATA WRAPPER nowhere`)
	exec1(t, d, `CREATE SERVER far FOREIGN DATA WRAPPER nowhere`)
	exec1(t, d, `CREATE FOREIGN TABLE remote (a int) SERVER far`)
	_ = d.Close(ctx)
	in = c.input()
	in.Mode = clonesnap.ModeStructure
	in.Nonce = "ba9876543210"
	tk = c.run(in)
	if tk.State != task.Failed || tk.Error == nil || !strings.Contains(tk.Error.Message, "foreign table") {
		t.Fatalf("a foreign table: %s %+v", tk.State, tk.Error)
	}
	c.noPrivateLeft()
}
