// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/tablerestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// the live cluster of the test is its own instance
type liveTarget struct{ r *pgRig }

func (l liveTarget) Connect(ctx context.Context, db string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, l.r.in.DSN(db))
}

func (r *pgRig) exec(c *pgx.Conn, sql ...string) {
	r.t.Helper()
	for _, q := range sql {
		if _, err := c.Exec(context.Background(), q); err != nil {
			r.t.Fatalf("%s: %v", q, err)
		}
	}
}

// Design 15 on one server: a table and a database are restored to a named point through a scratch instance, loaded under a new name and never over an existing object.
func TestRestoreOfATableAndOfADatabaseToAPoint(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	admin := r.conn()
	r.exec(admin, `CREATE DATABASE appdb`)
	app, err := pgx.Connect(ctx, r.in.DSN("appdb"))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close(ctx)
	r.exec(app, `CREATE SCHEMA s1`,
		`CREATE TABLE s1.items (id int PRIMARY KEY, name text NOT NULL DEFAULT 'n', qty int CHECK (qty >= 0), note text GENERATED ALWAYS AS (upper(name)) STORED, seq serial)`,
		`CREATE INDEX items_name ON s1.items (name)`, `CREATE UNIQUE INDEX items_qty_id ON s1.items (qty, id)`,
		`INSERT INTO s1.items (id, name, qty) SELECT g, 'item' || g, g FROM generate_series(1, 3000) g`,
		`CREATE TABLE public.plain (a int, b text)`, `INSERT INTO public.plain SELECT g, 'p' || g FROM generate_series(1, 500) g`)
	r.exec(admin, `CHECKPOINT`)
	full, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Full, r.opts())
	if err != nil {
		t.Fatal(err)
	}
	// after the backup: more rows, the point, then the damage
	r.exec(app, `INSERT INTO s1.items (id, name, qty) SELECT g, 'item' || g, g FROM generate_series(3001, 4000) g`)
	r.exec(admin, `SELECT pg_create_restore_point('before_damage')`)
	r.exec(app, `DELETE FROM s1.items WHERE id > 10`, `DROP TABLE public.plain`)
	r.exec(admin, `SELECT pg_switch_wal()`)

	run := &tablerestore.Runner{Eng: r.eng, BinDir: pgtest.BinDir(), ScratchRoot: filepath.Join(r.in.Root, "sc")}
	point := engine.RecoveryTarget{Kind: engine.TargetName, Value: "before_damage"}
	dst := liveTarget{r}

	t.Run("one table to the point, under a new name", func(t *testing.T) {
		rep, err := run.RestoreTable(ctx, r.lin, full, point, "appdb", tablerestore.Object{Schema: "s1", Table: "items"}, tablerestore.Object{Schema: "s1", Table: "items_back"}, dst, "appdb")
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Tables) != 1 || rep.Tables[0].Rows != 4000 || rep.Tables[0].Constraints < 2 || rep.Tables[0].Indexes != 2 || len(rep.NotRestored) == 0 {
			t.Fatalf("%+v", rep)
		}
		if n := r.count(app, `SELECT count(*) FROM s1.items_back`); n != 4000 {
			t.Fatalf("%d rows", n)
		}
		if n := r.count(app, `SELECT count(*) FROM s1.items`); n != 10 {
			t.Fatalf("the live table was touched: %d", n)
		}
		// the generated column, the check, the primary key and the indexes are back; the default that took a sequence is not
		if n := r.count(app, `SELECT count(*) FROM s1.items_back WHERE note = upper(name)`); n != 4000 {
			t.Fatalf("generated column: %d", n)
		}
		if _, err := app.Exec(ctx, `INSERT INTO s1.items_back (id, name, qty) VALUES (1, 'x', 1)`); err == nil {
			t.Fatal("the primary key was not restored")
		}
		if _, err := app.Exec(ctx, `INSERT INTO s1.items_back (id, name, qty) VALUES (99999, 'x', -1)`); err == nil {
			t.Fatal("the check was not restored")
		}
		if n := r.count(app, `SELECT count(*) FROM pg_indexes WHERE schemaname = 's1' AND tablename = 'items_back'`); n != 3 {
			t.Fatalf("%d indexes", n)
		}
	})

	t.Run("a name that is taken is refused and nothing is made", func(t *testing.T) {
		_, err := run.RestoreTable(ctx, r.lin, full, point, "appdb", tablerestore.Object{Schema: "s1", Table: "items"}, tablerestore.Object{Schema: "s1", Table: "items"}, dst, "appdb")
		if !errors.Is(err, tablerestore.ErrExists) {
			t.Fatalf("%v", err)
		}
		if n := r.count(app, `SELECT count(*) FROM s1.items`); n != 10 {
			t.Fatalf("%d", n)
		}
	})

	t.Run("a table that was dropped after the point comes back from it", func(t *testing.T) {
		rep, err := run.RestoreTable(ctx, r.lin, full, point, "appdb", tablerestore.Object{Schema: "public", Table: "plain"}, tablerestore.Object{Schema: "public", Table: "plain_back"}, dst, "appdb")
		if err != nil || rep.Tables[0].Rows != 500 {
			t.Fatalf("%+v %v", rep, err)
		}
	})

	t.Run("a table that does not exist at the point is refused", func(t *testing.T) {
		_, err := run.RestoreTable(ctx, r.lin, full, point, "appdb", tablerestore.Object{Schema: "s1", Table: "nothing"}, tablerestore.Object{Schema: "s1", Table: "n2"}, dst, "appdb")
		if err == nil || !strings.Contains(err.Error(), "does not exist at that point") {
			t.Fatalf("%v", err)
		}
	})

	t.Run("a database to the point", func(t *testing.T) {
		rep, err := run.RestoreDatabase(ctx, r.lin, full, point, "appdb", "appdb_back", dst)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Tables) != 2 { // at the point appdb has s1.items and public.plain
			t.Fatalf("%+v", rep.Tables)
		}
		back, err := pgx.Connect(ctx, r.in.DSN("appdb_back"))
		if err != nil {
			t.Fatal(err)
		}
		defer back.Close(ctx)
		if n := r.count(back, `SELECT count(*) FROM s1.items`); n != 4000 {
			t.Fatalf("%d", n)
		}
		if n := r.count(back, `SELECT count(*) FROM public.plain`); n != 500 {
			t.Fatalf("%d", n)
		}
		// a second run into the same name is refused
		if _, err := run.RestoreDatabase(ctx, r.lin, full, point, "appdb", "appdb_back", dst); !errors.Is(err, tablerestore.ErrExists) {
			t.Fatalf("%v", err)
		}
	})

	t.Run("a table that cannot be loaded leaves nothing, and a database that cannot be loaded is dropped", func(t *testing.T) {
		r.exec(app, `CREATE TYPE mood AS ENUM ('a', 'b')`, `CREATE TABLE s1.moody (id int, m mood)`, `INSERT INTO s1.moody VALUES (1, 'a')`)
		r.exec(admin, `CREATE DATABASE other`)
		b2, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Incremental, r.opts())
		if err != nil {
			t.Fatal(err)
		}
		// a point after the backup: a point before it can never be reached from it
		r.exec(admin, `SELECT pg_create_restore_point('with_type')`, `SELECT pg_switch_wal()`)
		pt2 := engine.RecoveryTarget{Kind: engine.TargetName, Value: "with_type"}
		// the type is in appdb and not in other: the table cannot be created there
		_, err = run.RestoreTable(ctx, r.lin, b2, pt2, "appdb", tablerestore.Object{Schema: "s1", Table: "moody"}, tablerestore.Object{Schema: "public", Table: "moody"}, dst, "other")
		if err == nil || !strings.Contains(err.Error(), "mood") {
			t.Fatalf("a table of a type that the target lacks: %v", err)
		}
		oc, _ := pgx.Connect(ctx, r.in.DSN("other"))
		defer oc.Close(ctx)
		if n := r.count(oc, `SELECT count(*) FROM pg_class WHERE relname = 'moody'`); n != 0 {
			t.Fatalf("a failed restore left a table")
		}
		// a database restore of appdb makes a new database without the type: it fails and the database is dropped
		if _, err := run.RestoreDatabase(ctx, r.lin, b2, pt2, "appdb", "appdb_fail", dst); err == nil || !strings.Contains(err.Error(), "mood") {
			t.Fatalf("a database with a table of a missing type: %v", err)
		}
		if n := r.count(admin, `SELECT count(*) FROM pg_database WHERE datname = 'appdb_fail'`); n != 0 {
			t.Fatal("a failed database restore left the database")
		}
	})

	t.Run("a distributed table is refused, never half restored", func(t *testing.T) {
		// the catalogue of the sharding extension, in the form the reader looks for it
		r.exec(app, `CREATE SCHEMA kingres`, `CREATE TABLE kingres.dist_table (relid regclass)`, `CREATE TABLE s1.dist (id int)`, `INSERT INTO kingres.dist_table SELECT 's1.dist'::regclass`)
		b3, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Incremental, r.opts())
		if err != nil {
			t.Fatal(err)
		}
		r.exec(admin, `SELECT pg_create_restore_point('with_dist')`, `SELECT pg_switch_wal()`)
		pt3 := engine.RecoveryTarget{Kind: engine.TargetName, Value: "with_dist"}
		_, err = run.RestoreTable(ctx, r.lin, b3, pt3, "appdb", tablerestore.Object{Schema: "s1", Table: "dist"}, tablerestore.Object{Schema: "s1", Table: "dist2"}, dst, "appdb")
		if !errors.Is(err, tablerestore.ErrDistributed) {
			t.Fatalf("%v", err)
		}
		if _, err := run.RestoreDatabase(ctx, r.lin, b3, pt3, "appdb", "appdb_dist", dst); !errors.Is(err, tablerestore.ErrDistributed) {
			t.Fatalf("%v", err)
		}
		if n := r.count(admin, `SELECT count(*) FROM pg_database WHERE datname = 'appdb_dist'`); n != 0 {
			t.Fatal("a refused database restore made the database")
		}
	})
}
