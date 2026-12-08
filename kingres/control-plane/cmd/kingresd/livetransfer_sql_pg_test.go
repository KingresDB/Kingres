// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The SQL of liveOutRecords and readBaseline against the real migration 0059 (a PostgreSQL instance of its own).

func liveSysRecords(t *testing.T) (*pgx.Conn, livetransfer.Records, *pgtest.Instance) {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE "+sysdb.Database); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ('cluster.id', to_jsonb('cluster-test-1'::text)) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`); err != nil {
		t.Fatal(err)
	}
	// One connection serves the records, one transaction at a time.
	var mu sync.Mutex
	rec := livetransfer.Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
		mu.Lock()
		defer mu.Unlock()
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if err := f(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}}
	return conn, rec, in
}

func liveTargetConnection(t *testing.T, conn *pgx.Conn, name, purpose string) int64 {
	t.Helper()
	var id int64
	if err := conn.QueryRow(context.Background(), `INSERT INTO kingres_cp.transfer_connection (name, purpose, host, port, database_name, user_name, sslmode, created_by, created_by_oid)
		VALUES ($1, $2, '203.0.113.9', 5432, 'app', 'push', 'verify-full', 'alice', 16401) RETURNING connection_id`, name, purpose).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestLiveOutRecordsOnARealSystemDatabase(t *testing.T) {
	conn, rec, _ := liveSysRecords(t)
	ctx := context.Background()
	target := liveTargetConnection(t, conn, "t1", "target")
	source := liveTargetConnection(t, conn, "s1", "source")
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	r := liveOutRecords{records: rec, now: func() time.Time { return now }}

	if ok, err := r.IsTarget(ctx, target); err != nil || !ok {
		t.Errorf("IsTarget(target): %v %v", ok, err)
	}
	if ok, err := r.IsTarget(ctx, source); err != nil || ok {
		t.Errorf("IsTarget(source): %v %v", ok, err)
	}
	if ok, err := r.IsTarget(ctx, 9999); err != nil || ok {
		t.Errorf("IsTarget(missing): %v %v", ok, err)
	}

	start := func(db string, maxActive int) (int64, error) {
		return r.Insert(ctx, liveStartRecord{Database: db, ConnectionID: target, AdoptTables: []string{"public.b"}, Acknowledge: []string{"trusted_target"},
			Report:     livetransfer.Report{Digest: "d1", CanStart: true},
			Pin:        livePin{Groups: []int{0, 1}, MapGroup: 0, Tables: []livetransfer.Table{{Schema: "public", Name: "a", Kind: livetransfer.KindHash}}},
			Baseline:   liveBaseline{Structure: map[string]string{"public.a": "abc"}, Endpoints: map[string][]string{"0": {"h:1"}}},
			Tables:     []livetransfer.Table{{Schema: "public", Name: "a", Kind: livetransfer.KindHash}, {Schema: "public", Name: "b", Kind: livetransfer.KindReference}, {Schema: "s2", Name: "c", Kind: livetransfer.KindLocal}},
			MaxOutDays: 3, MaxActive: maxActive, By: livetransfer.Actor{Name: "alice", OID: 16401}})
	}
	id, err := start("shop", 2)
	if err != nil || id == 0 {
		t.Fatalf("%d %v", id, err)
	}
	got, err := r.Get(ctx, id)
	if err != nil || got.State != "ready" || got.Mode != "push" || got.Database != "shop" || got.Connection == nil || *got.Connection != target || got.ExpiresAt == nil || !got.ExpiresAt.Equal(now.Add(72*time.Hour)) {
		t.Fatalf("%+v %v", got, err)
	}
	// the three tables of the plan are rows, the adopted one marked, the kinds in the columns of the migration
	rows, err := conn.Query(ctx, `SELECT schema_name || '.' || table_name, kind, adopted, state FROM kingres_cp.live_transfer_table WHERE transfer_id = $1 ORDER BY 1`, id)
	if err != nil {
		t.Fatal(err)
	}
	type tr struct {
		name, kind, state string
		adopted           bool
	}
	var trs []tr
	for rows.Next() {
		var x tr
		if err := rows.Scan(&x.name, &x.kind, &x.adopted, &x.state); err != nil {
			t.Fatal(err)
		}
		trs = append(trs, x)
	}
	rows.Close()
	want := []tr{{"public.a", "distributed", "pending", false}, {"public.b", "reference", "pending", true}, {"s2.c", "local", "pending", false}}
	if len(trs) != 3 || trs[0] != want[0] || trs[1] != want[1] || trs[2] != want[2] {
		t.Errorf("tables: %+v", trs)
	}
	// Recheck reads the record back: the digest, the pin, the baseline, the options
	rc, err := r.Recheck(ctx, id)
	if err != nil || rc.Database != "shop" || rc.ConnectionID != target || rc.Digest != "d1" || rc.State != "ready" || rc.Pin == nil || len(rc.Pin.Groups) != 2 ||
		rc.Baseline == nil || rc.Baseline.Structure["public.a"] != "abc" || len(rc.AdoptTables) != 1 || len(rc.Acknowledge) != 1 {
		t.Fatalf("%+v %v", rc, err)
	}
	if _, err := r.Recheck(ctx, 9999); !errors.Is(err, livetransfer.ErrNotFound) {
		t.Errorf("recheck of a missing record: %v", err)
	}
	// the unique index: one active transfer per database refuses a second as ErrActive, and the failed insert leaves no table rows behind
	if _, err := start("shop", 0); !errors.Is(err, livetransfer.ErrActive) {
		t.Errorf("a second transfer of the same database: %v", err)
	}
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.live_transfer_table`).Scan(&n); err != nil || n != 3 {
		t.Errorf("%d table rows after a refused insert: %v", n, err)
	}
	// the count under the advisory lock: maxActive 2, one active, a second database starts, a third is refused with the count
	other, err := start("other", 2)
	if err != nil {
		t.Fatal(err)
	}
	_, err = start("third", 2)
	var ma *maxActiveError
	if !errors.As(err, &ma) || ma.Active != 2 {
		t.Errorf("the third start: %v", err)
	}
	if c, err := r.Active(ctx); err != nil || c != 2 {
		t.Errorf("active: %d %v", c, err)
	}
	// an ended transfer frees the count and the database name
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state = 'abandoned' WHERE transfer_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := start("third", 2); err != nil {
		t.Errorf("a start after one ended: %v", err)
	}
	if _, err := start("shop", 0); err != nil {
		t.Errorf("a new transfer of a database whose transfer ended: %v", err)
	}
	all, err := r.List(ctx)
	if err != nil || len(all) != 4 || all[0].ID < all[len(all)-1].ID {
		t.Errorf("the list (newest first): %d %v", len(all), err)
	}
	// Move is conditional and sets or clears the detail
	if moved, err := r.Move(ctx, other, "copying", "preparing", ""); err != nil || moved {
		t.Errorf("a move from the wrong state: %v %v", moved, err)
	}
	if moved, err := r.Move(ctx, other, "ready", "preparing", "by_hand"); err != nil || !moved {
		t.Fatalf("%v %v", moved, err)
	}
	if s, _ := r.Get(ctx, other); s.State != "preparing" || s.Detail == nil || *s.Detail != "by_hand" {
		t.Errorf("%+v", s)
	}
	if moved, _ := r.Move(ctx, other, "preparing", "copying", ""); !moved {
		t.Fatal("move without detail")
	}
	if s, _ := r.Get(ctx, other); s.Detail != nil {
		t.Errorf("an empty detail must be NULL: %v", *s.Detail)
	}
	if _, err := r.Get(ctx, 9999); !errors.Is(err, livetransfer.ErrNotFound) {
		t.Errorf("get of a missing record: %v", err)
	}
	// the summary carries the sequence setting of the progress
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = progress || jsonb_build_object('sequences', jsonb_build_object('at', '2026-12-08T09:00:00Z'::text, 'result', 'ok')) WHERE transfer_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if s, err := r.Get(ctx, id); err != nil || s.SequencesSetAt == nil || s.SequencesResult == nil || *s.SequencesResult != "ok" || s.SequencesSetAt.UTC().Hour() != 9 {
		t.Errorf("%+v %v", s, err)
	}
}

func TestReadBaselineOnARealSystemDatabase(t *testing.T) {
	conn, rec, _ := liveSysRecords(t)
	ctx := context.Background()
	read := readBaseline(rec)
	var bare, full int64
	if err := conn.QueryRow(ctx, `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, name_hex, cluster_id, options, created_by, created_by_oid)
		VALUES ('out', 'bare', 'streaming', '0123abcd', 'c1', '{}', 'alice', 16401) RETURNING transfer_id`).Scan(&bare); err != nil {
		t.Fatal(err)
	}
	db, pin, base, err := read(ctx, bare)
	if err != nil || db != "bare" || pin != nil || base != nil {
		t.Errorf("a transfer with no progress: %q %v %v %v", db, pin, base, err)
	}
	if err := conn.QueryRow(ctx, `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, name_hex, cluster_id, options, progress, created_by, created_by_oid)
		VALUES ('out', 'full', 'streaming', '0123abcd', 'c1', '{}', '{"plan": {"groups": [0, 2], "mapGroup": 2, "tables": [{"Schema": "public", "Name": "t", "Kind": "hash", "Group": 0}]},
		"baseline": {"structure": {"public.t": "h1"}, "endpoints": {"0": ["a:1", "b:2"]}}, "rows": 5}', 'alice', 16401) RETURNING transfer_id`).Scan(&full); err != nil {
		t.Fatal(err)
	}
	db, pin, base, err = read(ctx, full)
	if err != nil || db != "full" || pin == nil || base == nil || pin.MapGroup != 2 || len(pin.Groups) != 2 || len(pin.Tables) != 1 || pin.Tables[0].Name != "t" ||
		base.Structure["public.t"] != "h1" || len(base.Endpoints["0"]) != 2 {
		t.Errorf("%q %+v %+v %v", db, pin, base, err)
	}
	// a progress whose baseline is the JSON null is no baseline; a progress that does not read is an error that names no content
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = '{"plan": null, "baseline": null}' WHERE transfer_id = $1`, full); err != nil {
		t.Fatal(err)
	}
	if _, pin, base, err = read(ctx, full); err != nil || pin != nil || base != nil {
		t.Errorf("JSON null: %v %v %v", pin, base, err)
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = '{"plan": {"groups": "x"}}' WHERE transfer_id = $1`, full); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = read(ctx, full); err == nil {
		t.Error("a plan that does not read was accepted")
	}
	if _, _, _, err = read(ctx, 9999); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a missing transfer: %v", err)
	}
}

// dependsOn runs dependsSQL for a table and returns "text|carried" lines.
func dependsOn(t *testing.T, conn *pgx.Conn, table string) []string {
	t.Helper()
	rows, err := conn.Query(context.Background(), dependsSQL, table)
	if err != nil {
		t.Fatalf("%s: %v", table, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			t.Fatal(err)
		}
		out = append(out, a+"|"+b)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// The dependency query against a real catalogue: what it blocks and what it carries (design 27.16, reviews F13 and N1).
func TestDependsSQLOnARealServer(t *testing.T) {
	_, _, in := liveSysRecords(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	for _, q := range []string{
		`CREATE SCHEMA app`,
		`CREATE TYPE app.mood AS ENUM ('a', 'b')`,
		`CREATE TYPE app.ext_mood AS ENUM ('x')`,
		`CREATE DOMAIN app.posint AS int CHECK (VALUE > 0)`,
		`CREATE DOMAIN app.moodd AS app.mood`,
		`CREATE DOMAIN app.extd AS app.ext_mood`,
		`CREATE TYPE app.pair AS (a int, b int)`,
		`CREATE TYPE app.span AS RANGE (subtype = int4)`,
		`CREATE SEQUENCE app.sq`,
		// an enum that an extension owns: the catalogue records a dependency of kind 'e'
		`ALTER EXTENSION plpgsql ADD TYPE app.ext_mood`,
		`CREATE TABLE app.plain (id int PRIMARY KEY, n text, m app.mood, ms app.mood[], d app.posint, dm app.moodd, arr int[])`,
		`CREATE TABLE app.composite (id int, p app.pair)`,
		`CREATE TABLE app.ranged (id int, r app.span)`,
		`CREATE TABLE app.ranged_arr (id int, r app.span[])`,
		`CREATE TABLE app.extenum (id int, e app.ext_mood)`,
		`CREATE TABLE app.extdom (id int, e app.extd)`,
		`CREATE TABLE app.serial (id serial PRIMARY KEY, v bigserial)`,
		`CREATE TABLE app.ident (id int GENERATED ALWAYS AS IDENTITY, v int GENERATED BY DEFAULT AS IDENTITY)`,
		`CREATE TABLE app.byseq (id bigint DEFAULT nextval('app.sq'))`,
		`CREATE TABLE app.bytext (id bigint DEFAULT nextval(current_setting('app.seqname', true)::regclass))`,
		// review L4: a nextval of text next to a reference to a table (not a sequence) through a regclass must still be a blocker
		`CREATE TABLE app.mixed (id bigint DEFAULT nextval('app.sq'::text) + 'app.plain'::regclass::oid::bigint)`,
		`CREATE OPERATOR CLASS app.myops FOR TYPE int4 USING btree AS OPERATOR 1 <, OPERATOR 2 <=, OPERATOR 3 =, OPERATOR 4 >=, OPERATOR 5 >, FUNCTION 1 btint4cmp(int4, int4)`,
		`CREATE TABLE app.customidx (id int)`,
		`CREATE INDEX ci ON app.customidx (id app.myops)`,
		`CREATE TABLE app.stdidx (id int, t text)`,
		`CREATE INDEX si ON app.stdidx (id, t text_pattern_ops)`,
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	has := func(lines []string, want string) bool {
		for _, l := range lines {
			if l == want || (strings.HasSuffix(want, "|false") && strings.HasSuffix(l, "|false") && strings.Contains(l, strings.TrimSuffix(want, "|false"))) {
				return true
			}
		}
		return false
	}
	for _, tc := range []struct {
		table string
		want  []string // "substring|carried"; an empty list means no line at all
	}{
		{"app.plain", nil},
		{"app.composite", []string{"column p has the type app.pair|false"}},
		{"app.ranged", []string{"column r has the type app.span|false"}},
		{"app.ranged_arr", []string{"column r has the type app.span[]|false"}},
		{"app.extenum", []string{"column e has the type app.ext_mood|false"}},
		{"app.extdom", []string{"column e has the type app.extd|false"}},
		{"app.serial", []string{"column id takes its default from a sequence|true", "column v takes its default from a sequence|true"}},
		{"app.ident", []string{"column id is an identity column|true", "column v is an identity column|true"}},
		{"app.byseq", []string{"column id takes its default from a sequence|true"}},
		{"app.bytext", []string{"column id calls nextval on a name that the catalogue does not follow (nextval of text)|false"}},
		{"app.mixed", []string{"column id calls nextval on a name that the catalogue does not follow (nextval of text)|false"}},
		{"app.customidx", []string{"index ci uses the operator class myops|false"}},
		{"app.stdidx", nil},
	} {
		got := dependsOn(t, c, tc.table)
		if len(got) != len(tc.want) {
			t.Errorf("%s: %v, want %v", tc.table, got, tc.want)
			continue
		}
		for _, w := range tc.want {
			if !has(got, w) {
				t.Errorf("%s: %v lacks %q", tc.table, got, w)
			}
		}
	}
}

// The recorder of the endpoints that a subscription is made with changes the endpoints of that group in the stored baseline and nothing else (the other groups, the primaries
// and the structure stay), and the readers then see the stored list.
func TestRecordEndpointsChangesOnlyTheGroupOfTheSubscription(t *testing.T) {
	conn, rec, _ := liveSysRecords(t)
	ctx := context.Background()
	target := liveTargetConnection(t, conn, "t1", "target")
	r := liveOutRecords{records: rec, now: time.Now}
	base := liveBaseline{Structure: map[string]string{"public.a": "abc"}, Endpoints: map[string][]string{"0": {"p0:1", "s0:2"}, "1": {"p1:1", "s1:2"}}, Primaries: map[string]string{"0": "p0:1", "1": "p1:1"}}
	id, err := r.Insert(ctx, liveStartRecord{Database: "shop", ConnectionID: target, Acknowledge: []string{"trusted_target"}, Report: livetransfer.Report{Digest: "d1", CanStart: true},
		Pin: livePin{Groups: []int{0, 1}, MapGroup: 0, Tables: []livetransfer.Table{{Schema: "public", Name: "a", Kind: livetransfer.KindHash}}}, Baseline: base,
		Tables: []livetransfer.Table{{Schema: "public", Name: "a", Kind: livetransfer.KindHash}}, MaxOutDays: 3, MaxActive: 2, By: livetransfer.Actor{Name: "alice", OID: 16401}})
	if err != nil {
		t.Fatal(err)
	}
	hook := recordEndpoints(rec, id)
	if err := hook(ctx, livetransfer.GroupPlan{Group: 1, Endpoints: []livetransfer.Endpoint{{Host: "p1", Port: 1}}}); err != nil {
		t.Fatal(err)
	}
	_, _, got, err := readBaseline(rec)(ctx, id)
	if err != nil || got == nil {
		t.Fatalf("%v %v", got, err)
	}
	if strings.Join(got.Endpoints["0"], " ") != "p0:1 s0:2" || strings.Join(got.Endpoints["1"], " ") != "p1:1" || got.Primaries["1"] != "p1:1" || got.Structure["public.a"] != "abc" {
		t.Fatalf("the baseline after the record: %+v", got)
	}
	// a transfer without a baseline is not given one by the hook
	if err := recordEndpoints(rec, id+99)(ctx, livetransfer.GroupPlan{Group: 1}); err != nil {
		t.Fatal(err)
	}
}
