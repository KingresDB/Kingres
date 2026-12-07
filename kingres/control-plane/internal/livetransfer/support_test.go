// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
)

const supportPre = `
CREATE TYPE app.mood AS ENUM ('sad', 'ok');
CREATE TYPE app.unused AS ENUM ('x');
CREATE DOMAIN app.moody AS app.mood;
CREATE TYPE app.pair AS (a int, b int);
CREATE TABLE app.items (id bigint NOT NULL, m app.moody);
ALTER TABLE app.items ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (SEQUENCE NAME app.items_id_seq START WITH 1);
ALTER TABLE app.items OWNER TO bob;
CREATE TABLE public.t_plain (id integer NOT NULL);
CREATE SEQUENCE public.t_plain_id_seq AS integer START WITH 1;
ALTER SEQUENCE public.t_plain_id_seq OWNER TO bob;
ALTER SEQUENCE public.t_plain_id_seq OWNED BY public.t_plain.id;
ALTER TABLE ONLY public.t_plain ALTER COLUMN id SET DEFAULT nextval('public.t_plain_id_seq'::regclass);
CREATE SEQUENCE public.shared_seq;
CREATE TABLE public.other (id int DEFAULT nextval('public.shared_seq'::regclass));
CREATE SEQUENCE public.unrelated_seq;
CREATE TABLE public.notours (id int);
ALTER SEQUENCE public.unrelated_seq OWNED BY public.notours.id;
`

var supportTables = []Table{{Schema: "app", Name: "items", Kind: KindHash}, {Schema: "public", Name: "t_plain", Kind: KindHash}, {Schema: "public", Name: "other", Kind: KindHash}}

func TestSupportOfFindsWhatTheTablesUse(t *testing.T) {
	sup, err := SupportOf(supportPre, "", supportTables, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range sup.Objects {
		got = append(got, o.Kind+" "+o.Name+" owner="+o.Owner)
	}
	want := []string{
		"sequence public.t_plain_id_seq owner=public.t_plain",
		"sequence public.shared_seq owner=",
		"type app.mood owner=",
		"domain app.moody owner=",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("objects\n got %q\nwant %q", got, want)
	}
	// a schema that is not public is made first, the statement is the dump's own
	if first := sup.Objects[2].Stmts; len(first) != 2 || first[0].SQL != `CREATE SCHEMA IF NOT EXISTS "app"` || !strings.HasPrefix(first[1].SQL, "CREATE TYPE app.mood AS ENUM") {
		t.Errorf("%+v", first)
	}
	// the sequence that a table of the transfer does not use or own, and the composite type, are not carried
	for _, o := range sup.Objects {
		if strings.Contains(o.Name, "unrelated") || strings.Contains(o.Name, "unused") || strings.Contains(o.Name, "pair") {
			t.Errorf("%s is not used by a table of the transfer", o.Name)
		}
	}
}

func TestStructureOfKeepsTheOwnedBy(t *testing.T) {
	f, err := StructureOf(supportPre, "", supportTables)
	if err != nil {
		t.Fatal(err)
	}
	sts, err := f(Table{Schema: "public", Name: "t_plain"})
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, s := range sts {
		all = append(all, s.SQL)
	}
	text := strings.Join(all, "\n")
	if !strings.Contains(text, "ALTER SEQUENCE public.t_plain_id_seq OWNED BY public.t_plain.id") || !strings.Contains(text, "SET DEFAULT nextval") {
		t.Errorf("the owned by or the default is not kept:\n%s", text)
	}
	if strings.Contains(text, "OWNER TO") || strings.Contains(text, "CREATE SEQUENCE") {
		t.Errorf("a statement that is not the structure of a table is kept:\n%s", text)
	}
	other, _ := f(Table{Schema: "public", Name: "other"})
	for _, s := range other {
		if strings.Contains(s.SQL, "unrelated_seq") {
			t.Error("the owned by of a table that is not in the transfer reached another table")
		}
	}
}

func supportRun(t *testing.T) (*OutRun, *fakeJournal, *fakeTarget, *[]string) {
	r, j, _, tg, log := newRun()
	sup, err := SupportOf(supportPre, "", supportTables, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Support = func() (Support, error) { return sup, nil }
	r.Tables = supportTables
	return r, j, tg, log
}

func TestSupportIsMadeBeforeTheTablesWithTheMarker(t *testing.T) {
	r, j, _, log := supportRun(t)
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	order := []string{"CREATE SEQUENCE public.t_plain_id_seq", "CREATE SEQUENCE public.shared_seq", "CREATE TYPE app.mood", "CREATE DOMAIN app.moody", "CREATE TABLE", "CREATE SUBSCRIPTION"}
	last := -1
	for _, o := range order {
		i := index(*log, o)
		if i < 0 || i < last {
			t.Fatalf("%q at %d after %d:\n%s", o, i, last, strings.Join(*log, "\n"))
		}
		last = i
	}
	// the statement and its marker are one command
	for _, l := range *log {
		if strings.Contains(l, "CREATE TYPE app.mood") && !strings.Contains(l, "COMMENT ON TYPE") {
			t.Errorf("the type is made without its marker in the same command: %s", l)
		}
		if strings.Contains(l, "CREATE SEQUENCE public.shared_seq") && !strings.Contains(l, "COMMENT ON SEQUENCE") {
			t.Errorf("the sequence is made without its marker: %s", l)
		}
	}
	kinds := map[string]bool{}
	for _, o := range j.objs {
		if o.State != ObjCreated {
			t.Errorf("%s is %s", o.key(), o.State)
		}
		kinds[o.Kind] = true
	}
	for _, k := range []string{KindType, KindDomain, KindSequence} {
		if !kinds[k] {
			t.Errorf("no journal record of kind %s", k)
		}
	}
}

func TestSupportThatIsNotOurs(t *testing.T) {
	r, _, tg, _ := supportRun(t)
	tg.have = map[string]string{"type/app.mood": "somebody else's"}
	if err := r.Prepare(context.Background()); err == nil || !strings.Contains(err.Error(), "not this transfer's") {
		t.Fatalf("a type of somebody else was taken: %v", err)
	}
	if index(*tg.log, "DROP TYPE") >= 0 {
		t.Error("a type without the marker was dropped")
	}
	// one that carries the marker is dropped and made again
	r, _, tg, log := supportRun(t)
	m, _ := Marker(r.Identity)
	tg.have = map[string]string{"sequence/public.shared_seq": m}
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d, c := index(*log, "DROP SEQUENCE \"public\".\"shared_seq\""), index(*log, "CREATE SEQUENCE public.shared_seq"); d < 0 || c < d {
		t.Errorf("the object of this transfer was not made again (%d, %d)", d, c)
	}
}

func TestATableThatIsMadeAgainMakesItsOwnedSequenceAgain(t *testing.T) {
	r, _, tg, log := supportRun(t)
	m, _ := Marker(r.Identity)
	// the table exists with the marker (an earlier run died after it) and its owned sequence went with... it is gone
	tg.have = map[string]string{"table/public.t_plain": m}
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	drop := index(*log, `DROP TABLE "public"."t_plain"`)
	if drop < 0 {
		t.Fatal("the marked table was not dropped")
	}
	n := 0
	for i, l := range *log {
		if strings.Contains(l, "CREATE SEQUENCE public.t_plain_id_seq") {
			n++
			if n == 2 && i < drop {
				t.Error("the sequence was made again before the table was dropped")
			}
		}
	}
	if n != 2 {
		t.Errorf("the owned sequence was made %d times, want 2 (once with the support, once after the drop)", n)
	}
}

func TestTeardownDropsWhatTheTablesNeededAfterTheTables(t *testing.T) {
	r, _, tg, log := supportRun(t)
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	*log = (*log)[:0]
	tg.queryText = &tg.marker
	tg.marker = mustMarker(t, r)
	if _, err := r.Teardown(context.Background(), TeardownOptions{RemoveTargetTables: true}); err != nil {
		t.Fatal(err)
	}
	order := []string{`DROP TABLE "public"."t_plain"`, `DROP SEQUENCE "public"."t_plain_id_seq"`, `DROP DOMAIN "app"."moody"`, `DROP TYPE "app"."mood"`}
	last := -1
	for _, o := range order {
		i := index(*log, o)
		if i < 0 || i < last {
			t.Fatalf("%q at %d after %d:\n%s", o, i, last, strings.Join(*log, "\n"))
		}
		last = i
	}
	// an object that is not ours is left, and one that is gone is not an error
	r, j, tg, log := supportRun(t)
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	*log = (*log)[:0]
	other := "somebody else's"
	tg.queryText = &other
	if _, err := r.Teardown(context.Background(), TeardownOptions{RemoveTargetTables: true}); err != nil {
		t.Fatal(err)
	}
	if index(*log, "DROP SEQUENCE") >= 0 || index(*log, "DROP TYPE") >= 0 || index(*log, "DROP DOMAIN") >= 0 {
		t.Error("an object without the marker was dropped")
	}
	for _, o := range j.objs {
		if isTargetObject(o.Kind) && o.State != ObjLeft {
			t.Errorf("%s is %s", o.key(), o.State)
		}
	}
	r, j, tg, _ = supportRun(t)
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	absent := AbsentMarker
	tg.queryText = &absent
	if _, err := r.Teardown(context.Background(), TeardownOptions{RemoveTargetTables: true}); err != nil {
		t.Fatal(err)
	}
	for _, o := range j.objs {
		if isTargetObject(o.Kind) && o.State != ObjDropped {
			t.Errorf("%s is %s, an object that is gone is dropped", o.key(), o.State)
		}
	}
}

func mustMarker(t *testing.T, r *OutRun) string {
	m, err := Marker(r.Identity)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The dump of a real pg_dump (the fixture of dumpnorm) gives the serial sequence, its owner and the enum and domain that a table uses.
func TestSupportOfARealDump(t *testing.T) {
	for _, major := range []string{"pg18", "pg19"} {
		pre, err := os.ReadFile("../dumpnorm/testdata/" + major + "/pre-data.sql")
		if err != nil {
			t.Skip("the fixture is not there")
		}
		sup, err := SupportOf(string(pre), "", []Table{{Schema: "public", Name: "t_plain"}, {Schema: "app", Name: "items"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, o := range sup.Objects {
			got = append(got, o.Kind+" "+o.Name+" "+o.Owner)
		}
		if want := []string{"sequence public.t_plain_id_seq public.t_plain", "type app.mood ", "domain app.posint "}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q, want %q", major, got, want)
		}
	}
}
