// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// defaultRecords keeps the object records as the store does; fail makes the write of that state fail once, which stands for a stop of the server at that point.
type defaultRecords struct {
	cutObjects
	fail string
}

func (c *defaultRecords) PutObject(_ context.Context, _ int64, side, kind, name, state string) error {
	if c.fail == state {
		c.fail = ""
		return errors.New("stopped here")
	}
	for i, o := range c.objs {
		if o.Side == side && o.Kind == kind && o.Name == name {
			c.objs[i].State = state
			return nil
		}
	}
	c.objs = append(c.objs, cdcstore.Object{Side: side, Kind: kind, Name: name, State: state})
	return nil
}

// With KINGRES_TEST_SOURCE_URL set to a PostgreSQL (a superuser), the defaults of a cutover and of its cancel are tried on a real server (it stands for the target).
func TestColumnDefaultsOfACutoverOnARealServer(t *testing.T) {
	url := os.Getenv("KINGRES_TEST_SOURCE_URL")
	if url == "" {
		t.Skip("KINGRES_TEST_SOURCE_URL is not set")
	}
	ctx := context.Background()
	c, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	exec := func(q string) {
		t.Helper()
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(q, ": ", err)
		}
	}
	show := func(col string) string {
		t.Helper()
		var e string
		if err := c.QueryRow(ctx, `SELECT coalesce((SELECT pg_get_expr(d.adbin, d.adrelid) FROM pg_attrdef d JOIN pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum
WHERE d.adrelid = 'kingres_def.t'::regclass AND a.attname = $1), '')`, col).Scan(&e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	defaults := []cdccutover.PlanDefault{{Table: "s.t", Column: "a", Expression: "'1'"}, {Table: "s.t", Column: "b", Expression: "'x'"}, {Table: "s.t", Column: "c", Expression: "now()"}}
	plan, _ := json.Marshal(cdccutover.Plan{Defaults: defaults})
	pl := &cutPlan{ByName: map[string]cdcstore.TableRecord{"s.t": {SourceSchema: "s", SourceTable: "t", TargetSchema: "kingres_def", TargetTable: "t", Kind: "distributed", State: "mirrored"}}}
	cut := &defaultRecords{}
	d, rr, _ := nativeDriver("cutover")
	d.Cut = cut
	d.Target = func(ctx context.Context, _ string) (*pgx.Conn, error) { return pgx.Connect(ctx, url) }
	m := cdcstore.Mirror{ID: 4, Database: "d"}
	set := func() error { return d.cutoverDefaults(ctx, m, cdcstore.Cutover{Plan: plan}, pl) }
	cancel := func() {
		t.Helper()
		if err := d.dropDefaults(ctx, m, c); err != nil {
			t.Fatal(err)
		}
	}
	fresh := func() {
		exec("DROP SCHEMA IF EXISTS kingres_def CASCADE")
		exec("CREATE SCHEMA kingres_def")
		exec("CREATE TABLE kingres_def.t (a int, b text, c timestamptz)")
		cut.objs, cut.fail = nil, ""
	}
	defer exec("DROP SCHEMA IF EXISTS kingres_def CASCADE")
	want := func(a, b, cc string) {
		t.Helper()
		if show("a") != a || show("b") != b || show("c") != cc {
			t.Fatalf("defaults a=%q b=%q c=%q, want %q %q %q; records %v", show("a"), show("b"), show("c"), a, b, cc, cut.objs)
		}
	}

	// set, repeat, cancel
	fresh()
	for i := 0; i < 2; i++ {
		if err := set(); err != nil {
			t.Fatal(err)
		}
	}
	want("1", "'x'::text", "now()")
	cancel()
	want("", "", "")

	// a default the administrator set before the cutover is neither overwritten nor dropped, even when it is the same text as ours
	fresh()
	exec("ALTER TABLE kingres_def.t ALTER a SET DEFAULT 7")
	exec("ALTER TABLE kingres_def.t ALTER b SET DEFAULT 'x'")
	before := len(rr.events)
	if err := set(); err != nil {
		t.Fatal(err)
	}
	want("7", "'x'::text", "now()")
	if len(rr.events) != before+2 {
		t.Errorf("the two kept columns are reported: %v", rr.events[before:])
	}
	cancel()
	want("7", "'x'::text", "")

	// a default changed after the cutover set it stays at a cancel
	fresh()
	if err := set(); err != nil {
		t.Fatal(err)
	}
	exec("ALTER TABLE kingres_def.t ALTER a SET DEFAULT 9")
	cancel()
	want("9", "", "")

	// a stop at each write of a record: the repeat recognises its own work and the cancel takes it away
	for _, at := range []string{"planned", "created"} {
		fresh()
		cut.fail = at
		if err := set(); err == nil || !strings.Contains(err.Error(), "stopped here") {
			t.Fatalf("%s: %v", at, err)
		}
		if at == "planned" {
			want("", "", "")
		} else {
			want("1", "", "")
		}
		before := len(rr.events)
		if err := set(); err != nil {
			t.Fatal(err)
		}
		want("1", "'x'::text", "now()")
		if len(rr.events) != before {
			t.Errorf("%s: its own work is not reported as somebody else's: %v", at, rr.events[before:])
		}
		cancel()
		want("", "", "")
	}
	// a stop between the record "planned" and the commit leaves a record with no default
	fresh()
	cut.objs = []cdcstore.Object{{Side: "target", Kind: defaultKind, Name: defaultRecordName("kingres_def", "t", "a", "1"), State: "planned"}}
	if err := set(); err != nil {
		t.Fatal(err)
	}
	want("1", "'x'::text", "now()")
	cancel()
	want("", "", "")

	// the source's settings do not change how a default is read, and the session keeps them
	fresh()
	for _, q := range []string{"SET IntervalStyle = 'sql_standard'", "SET DateStyle = 'SQL, DMY'", "SET extra_float_digits = -10", "SET quote_all_identifiers = on",
		"CREATE TABLE kingres_def.src (i interval DEFAULT '-1 days -2 hours', d date DEFAULT DATE '2020-02-01', f float8 DEFAULT 0.1234567890123456, s text DEFAULT E'a\\\\b', n timestamptz DEFAULT now())"} {
		exec(q)
	}
	var version int
	if err := c.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 190000 {
		exec("SET standard_conforming_strings = off")
	}
	defs, err := cdcnative.ReadDefaults(ctx, c, "kingres_def", "src")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range defs {
		got = append(got, x.Column+"="+x.Expression)
	}
	wantText := `i='P-1DT-2H'::interval|d='2020-02-01'::date|f=0.1234567890123456|s='a\b'::text|n=now()`
	if strings.Join(got, "|") != wantText {
		t.Errorf("read:\n%s\nwant:\n%s", strings.Join(got, "|"), wantText)
	}
	var style string
	if err := c.QueryRow(ctx, "SHOW IntervalStyle").Scan(&style); err != nil || style != "sql_standard" {
		t.Errorf("the session is left as it was: %s %v", style, err)
	}
}

func TestTheNoteOfAZeroDateSaysWhatItBecomes(t *testing.T) {
	if got := zeroDateNote("src.items", "d", false, false); !strings.Contains(got, "becomes 0001-01-01") || !strings.Contains(got, "src.items") || !strings.Contains(got, "journal") {
		t.Error(got)
	}
	if got := zeroDateNote("src.items", "d", true, false); !strings.Contains(got, "becomes NULL") {
		t.Error(got)
	}
	if got := zeroDateNote("src.items", "d", false, true); !strings.Contains(got, "zero_date_in_key") {
		t.Error(got)
	}
}
