// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/dumpnorm"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlshape"
)

// The database export against a real instance of the build of this tree, in a private installation (KINGRES_PG_BIN): the catalog is read as the service
// role, pg_dump of the same build is run with the arguments of the exporter, and the dump of a database without the project's extensions is normalised and
// accepted by the shape grammar. The cluster tests (cmd/kingresd, internal/clustertest) cover the tables of the extensions.

func pgFacts(t *testing.T, c *pgx.Conn) *dbFacts {
	t.Helper()
	var f *dbFacts
	tx, err := c.BeginTx(context.Background(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if f, err = readDBFacts(context.Background(), tx); err != nil {
		t.Fatalf("readDBFacts: %v", err)
	}
	return f
}

func TestReadFactsAndDumpOfARealDatabase(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	ctx := context.Background()
	exec := func(qs ...string) {
		t.Helper()
		for _, q := range qs {
			if _, err := c.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	exec(
		"create database dbx_pg",
	)
	c = in.Connect(t, "dbx_pg")
	exec(
		"create schema app",
		"create type app.mood as enum ('sad', 'ok')",
		"create domain app.posint as int check (value > 0)",
		"create table public.t_plain (id serial primary key, name text not null default 'x', mood app.mood, qty app.posint, gen int generated always as (id * 2) stored)",
		"create table public.t_child (id int primary key, plain_id int references public.t_plain(id) on delete cascade, note text check (length(note) < 50))",
		"create index t_plain_name on public.t_plain (lower(name))",
		"comment on table public.t_plain is 'the plain table'",
		"create view public.v_plain as select id, name from public.t_plain",
		"create materialized view public.mv_plain as select count(*) as c from public.t_plain",
		"create table public.inh_parent (id int primary key, note text)",
		"create table public.inh_child (extra int) inherits (public.inh_parent)",
		"create table public.lp (id int, d date) partition by range (d)",
		"create table public.lp_2026 partition of public.lp for values from ('2026-01-01') to ('2027-01-01')",
		"create table public.lp_old partition of public.lp default",
		"create table app.items (id bigint generated always as identity primary key, label text)",
		"insert into public.t_plain (name, mood, qty) values ('Ada', 'ok', 3)",
		"select nextval('app.items_id_seq')",
	)
	f := pgFacts(t, c)
	if f.Encoding != "UTF8" || f.PGMajor < 18 {
		t.Errorf("database facts: %s %d", f.Encoding, f.PGMajor)
	}
	byName := map[string]dbTable{}
	for _, tb := range f.Tables {
		byName[tb.qualified()] = tb
	}
	if len(byName) != 8 {
		t.Errorf("tables: %d", len(byName))
	}
	if got := strings.Join(byName["public.t_plain"].Cols, ","); got != "id,name,mood,qty" {
		t.Errorf("the columns of the entry of t_plain are the columns that are not generated: %s", got)
	}
	if len(byName["public.t_plain"].Gen) != 1 || byName["public.t_plain"].Gen[0] != "gen" {
		t.Errorf("generated columns: %v", byName["public.t_plain"].Gen)
	}
	if f.treeRole(byName["public.lp"]) != "root" || f.treeRole(byName["public.lp_2026"]) != "leaf" || f.treeRole(byName["public.inh_parent"]) != "inheritanceParent" || f.treeRole(byName["public.inh_child"]) != "inheritanceChild" {
		t.Error("tree roles")
	}
	if len(f.Seqs) != 2 {
		t.Errorf("sequences: %+v", f.Seqs)
	}
	for _, s := range f.Seqs {
		if s.Name == "items_id_seq" && (s.Last != 1 || !s.Called) {
			t.Errorf("the state of the sequence of the identity column: %+v", s)
		}
		if s.Name == "t_plain_id_seq" && (s.Called && s.Last < 1) {
			t.Errorf("sequence %+v", s)
		}
	}
	if len(f.Unsupported) != 0 || f.LargeObjects != 0 || len(f.OIDColumns) != 0 || len(f.Extensions) != 1 || f.Extensions[0].Name != "plpgsql" {
		t.Errorf("unsupported %v large objects %d oid columns %v extensions %v", f.Unsupported, f.LargeObjects, f.OIDColumns, f.Extensions)
	}
	fp := f.fingerprint()
	exec("alter table public.t_child add column extra2 int")
	if pgFacts(t, c).fingerprint() == fp {
		t.Error("a column added does not change the fingerprint")
	}
	exec("alter table public.t_child drop column extra2")
	if pgFacts(t, c).fingerprint() != fp {
		t.Error("the fingerprint is not stable over a column added and dropped")
	}

	// The dump of the build of the instance, in the snapshot of a read-only transaction.
	o := &Ops{Transfer: &TransferConfig{PGBinDir: pgtest.BinDir(), Dir: t.TempDir()}}
	tx, err := c.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var snap string
	if err := tx.QueryRow(ctx, "select pg_export_snapshot()").Scan(&snap); err != nil {
		t.Fatal(err)
	}
	cfg := c.Config()
	pre, err := o.runDump(ctx, cfg, "pre-data", snap, f.PGMajor)
	if err != nil {
		t.Fatalf("pg_dump pre-data: %v", err)
	}
	post, err := o.runDump(ctx, cfg, "post-data", snap, f.PGMajor)
	if err != nil {
		t.Fatalf("pg_dump post-data: %v", err)
	}
	if !strings.Contains(pre, "\\restrict") && !strings.Contains(pre, "CREATE TABLE public.t_plain") {
		t.Errorf("the dump is not a dump:\n%s", pre)
	}
	norm, err := dumpnorm.Normalise(pre, post, f.normFacts())
	if err != nil {
		t.Fatalf("normalise: %v", err)
	}
	hints := f.inheritanceChildren()
	for name, text := range map[string]string{"pre-data.sql": norm.Pre, "views.sql": norm.Views, "post-data.sql": norm.Post} {
		plan, err := sqlshape.ParseFile(strings.NewReader(text), name, sqlshape.Hints{InheritanceChildren: hints})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, r := range plan.Refused {
			t.Errorf("%s: the grammar refuses %s: %s", name, r.Kind, r.Reason)
		}
	}
	if !strings.Contains(norm.Views, "CREATE VIEW public.v_plain") || !strings.Contains(norm.Views, "CREATE MATERIALIZED VIEW public.mv_plain") || strings.Contains(norm.Pre, "VIEW") {
		t.Errorf("views are not in the views file:\n%s", norm.Views)
	}
	_ = tx.Rollback(ctx)
	// Anything that an archive does not carry is found by the catalog before a dump is made.
	exec("create function public.f() returns int language sql as 'select 1'", "create unlogged table public.u (a int)", "select lo_create(0)")
	f2 := pgFacts(t, c)
	kinds := strings.Join(f2.Unsupported, "|")
	if !strings.Contains(kinds, "function: public.f") || !strings.Contains(kinds, "unlogged table: u") || f2.LargeObjects != 1 {
		t.Errorf("unsupported %q large objects %d", kinds, f2.LargeObjects)
	}
	// A table with a column of type oid is found too.
	exec("alter table public.t_child add column o oid")
	if f3 := pgFacts(t, c); len(f3.OIDColumns) != 1 || f3.OIDColumns[0] != "public.t_child.o" {
		t.Errorf("oid columns: %v", f3.OIDColumns)
	}
}

// A search_path that ALTER DATABASE set, with a schema of the tenant first, is not followed by the catalog reads even on a plain connection (B9, A1): the facts are
// read under "SET LOCAL search_path = pg_catalog". The functions of the tenant raise when called.
func TestFactsIgnoreTheSearchPathOfTheDatabase(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	ctx := context.Background()
	for _, q := range []string{"create database dbx_sp"} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	d := in.Connect(t, "dbx_sp")
	for _, q := range []string{
		"create table public.t (id int primary key, v text)",
		"create schema evil",
		"create function evil.format_type(oid, integer) returns text language plpgsql as $$ begin raise exception 'the function of the tenant ran'; end $$",
		"create function evil.pg_get_userbyid(oid) returns name language plpgsql as $$ begin raise exception 'the function of the tenant ran'; end $$",
		"alter database dbx_sp set search_path = evil, pg_catalog, public",
	} {
		if _, err := d.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	e := in.Connect(t, "dbx_sp")
	var sp string
	if err := e.QueryRow(ctx, "show search_path").Scan(&sp); err != nil || !strings.HasPrefix(sp, "evil") {
		t.Fatalf("the session does not have the search path of the database: %q %v", sp, err)
	}
	f := pgFacts(t, e)
	if len(f.Tables) != 1 || f.Tables[0].Name != "t" {
		t.Errorf("tables: %+v", f.Tables)
	}
}

// The table snapshots of phase 23 live in the schema kingres_snapshot of the user's database: the export does not see them (design 14.2, step 9 of the build order).
func TestFactsSkipTheSchemaOfTheTableSnapshots(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "create database dbx_snap"); err != nil {
		t.Fatal(err)
	}
	d := in.Connect(t, "dbx_snap")
	for _, q := range []string{
		"create table public.t (id int primary key)",
		"create schema kingres_snapshot",
		"create table kingres_snapshot.t1_abc (id int primary key)",
		"create sequence kingres_snapshot.s1",
	} {
		if _, err := d.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	f := pgFacts(t, in.Connect(t, "dbx_snap"))
	if len(f.Tables) != 1 || f.Tables[0].Name != "t" {
		t.Errorf("the export sees the table snapshots: %+v", f.Tables)
	}
}

// The text of a date or an interval that the facts carry into an archive does not follow the DateStyle and IntervalStyle of the database: a day written first or an
// interval of the sql_standard style would be read as another value, or not at all, where the archive is imported.
func TestFactsAreWrittenInOneDateAndIntervalStyle(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	run := func(c *pgx.Conn, qs ...string) {
		t.Helper()
		for _, q := range qs {
			if _, err := c.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	run(c, "create database dbx_style")
	d := in.Connect(t, "dbx_style")
	run(d,
		"create extension kingres_shard schema pg_catalog",
		"create extension kingres_timepart",
		fmt.Sprintf("select kingres.init_cluster('127.0.0.1', %d)", in.Port),
		"create table public.ev (id int, d date, primary key (id, d)) partition by range (d)",
		"create table public.ev_a partition of public.ev for values from ('2027-03-01') to ('2027-04-01')",
		"select kingres.create_distributed_table('public.ev', 'id', bucket_count => 2)",
		"insert into kingres.timepart_policy_data (schema_name, table_name, parent_oid, partition_every, create_ahead, retention, run_every, table_owner, created_by) "+
			"values ('public', 'ev', 'public.ev'::regclass, '1 month', '-1 days -02:00:00', '1 year 2 months', '1 hour', current_user, current_user)",
	)
	run(c,
		"alter database dbx_style set datestyle = 'German, DMY'",
		"alter database dbx_style set intervalstyle = 'sql_standard'",
	)
	f := pgFacts(t, in.Connect(t, "dbx_style"))
	var bounds []string
	for _, ps := range f.UserPart {
		for _, p := range ps {
			bounds = append(bounds, p.Bound)
		}
	}
	if got, want := strings.Join(bounds, "; "), "FROM ('2027-03-01') TO ('2027-04-01')"; got != want {
		t.Errorf("the bound of the partition: %q, want %q", got, want)
	}
	if len(f.Policies) != 1 {
		t.Fatalf("policies: %+v", f.Policies)
	}
	p := f.Policies[0]
	if got, want := strings.Join([]string{p.Every, p.Ahead, p.Retention, p.Run}, "; "), "1 mon; -1 days -02:00:00; 1 year 2 mons; 01:00:00"; got != want {
		t.Errorf("the intervals of the policy: %q, want %q", got, want)
	}
}
