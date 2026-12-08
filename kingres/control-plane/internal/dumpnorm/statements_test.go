// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package dumpnorm

import "testing"

func TestStatementsDescribe(t *testing.T) {
	src := `-- c
SET search_path = public;
CREATE TABLE public.orders (id bigint NOT NULL, "Odd Col" text) PARTITION BY RANGE (id);
CREATE TABLE public.orders_p1 PARTITION OF public.orders FOR VALUES FROM (0) TO (10);
CREATE UNIQUE INDEX orders_pk ON ONLY public.orders USING btree (id);
ALTER TABLE ONLY public.orders ADD CONSTRAINT orders_pkey PRIMARY KEY (id);
ALTER TABLE public.orders OWNER TO bob;
CREATE TABLE "My Schema"."T 1" (a int);
CREATE SEQUENCE public.s;
\restrict abc
`
	got, err := Statements(src)
	if err != nil {
		t.Fatal(err)
	}
	type want struct{ verb, table, parent string }
	ws := []want{
		{"set", "", ""},
		{"create table", "public.orders", ""},
		{"create table", "public.orders_p1", "public.orders"},
		{"create unique index", "public.orders", ""},
		{"alter table add constraint", "public.orders", ""},
		{"alter table owner to", "public.orders", ""},
		{"create table", "My Schema.T 1", ""},
		{"create sequence", "", ""},
	}
	if len(got) != len(ws) {
		t.Fatalf("got %d statements: %+v", len(got), got)
	}
	for i, w := range ws {
		g := got[i]
		if g.Verb != w.verb || g.Table != w.table || g.Parent != w.parent {
			t.Errorf("statement %d: got %+v want %+v", i, g, w)
		}
	}
}

func TestStatementsEndsInsideStatement(t *testing.T) {
	if _, err := Statements("CREATE TABLE a (x int"); err == nil {
		t.Fatal("an unterminated statement was accepted")
	}
}

// A column named partition, followed by of, is not a partition clause (review L8): the clause is looked for before the first parenthesis only.
func TestStatementsDoNotTakeAColumnNamedPartitionForAParent(t *testing.T) {
	got, err := Statements("CREATE TABLE public.t (partition of int, b int);\nCREATE TABLE public.c PARTITION OF public.t FOR VALUES IN (1);\n")
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	if got[0].Parent != "" || got[1].Parent != "public.t" {
		t.Errorf("parents %q %q", got[0].Parent, got[1].Parent)
	}
}

func TestStatementsSequencesAndTypes(t *testing.T) {
	src := `CREATE SEQUENCE public.t_id_seq AS integer START WITH 1;
ALTER SEQUENCE public.t_id_seq OWNED BY public.t.id;
CREATE TYPE app.mood AS ENUM ('sad', 'ok');
CREATE TYPE app.pair AS (a int, b int);
CREATE DOMAIN "My App".posint AS integer CONSTRAINT c CHECK ((VALUE > 0));
ALTER SEQUENCE public.t_id_seq OWNER TO bob;
`
	got, err := Statements(src)
	if err != nil {
		t.Fatal(err)
	}
	type want struct{ verb, name, table string }
	ws := []want{
		{"create sequence", "public.t_id_seq", ""},
		{"alter sequence owned by", "public.t_id_seq", "public.t"},
		{"create type enum", "app.mood", ""},
		{"create type", "app.pair", ""},
		{"create domain", "My App.posint", ""},
		{"alter sequence", "public.t_id_seq", ""},
	}
	if len(got) != len(ws) {
		t.Fatalf("got %d statements: %+v", len(got), got)
	}
	for i, w := range ws {
		if got[i].Verb != w.verb || got[i].Name != w.name || got[i].Table != w.table {
			t.Errorf("statement %d: got %q %q %q, want %+v", i, got[i].Verb, got[i].Name, got[i].Table, w)
		}
	}
}

func TestReferences(t *testing.T) {
	r := References(`ALTER TABLE ONLY public.t ALTER COLUMN id SET DEFAULT nextval('public.t_id_seq'::regclass)`)
	for _, n := range []string{"public.t", "public.t_id_seq"} {
		if !r[n] {
			t.Errorf("%s is not found in %v", n, r)
		}
	}
	r = References(`CREATE TABLE app.items (id bigint, m app.mood, d "My App".posint DEFAULT nextval('"My App"."S 1"'::regclass))`)
	for _, n := range []string{"app.items", "app.mood", "My App.posint", "My App.S 1"} {
		if !r[n] {
			t.Errorf("%s is not found in %v", n, r)
		}
	}
	if r["mood.x"] {
		t.Error("an invented pair")
	}
}

func TestStatementsMultiAction(t *testing.T) {
	got, err := Statements("ALTER TABLE public.t ALTER COLUMN a SET DEFAULT 1, OWNER TO bob;\nALTER TABLE public.t ADD CONSTRAINT p PRIMARY KEY (a, b);\nALTER TABLE public.t ALTER COLUMN a ADD GENERATED ALWAYS AS IDENTITY (SEQUENCE NAME public.s START WITH 1, INCREMENT BY 1);")
	if err != nil || len(got) != 3 {
		t.Fatal(err, got)
	}
	if !got[0].Multi || got[1].Multi || got[2].Multi {
		t.Errorf("%v %v %v", got[0].Multi, got[1].Multi, got[2].Multi)
	}
}

func TestStatementsMultiActionBrackets(t *testing.T) {
	src := "ALTER TABLE ONLY public.t ALTER COLUMN tags SET DEFAULT ARRAY['a'::text, 'b'::text];\n" +
		"ALTER TABLE ONLY public.t ALTER COLUMN a SET DEFAULT (b[1,2] + 1);\n" +
		"ALTER TABLE ONLY public.t ALTER COLUMN a SET DEFAULT b[1,2];\n" +
		"ALTER TABLE ONLY public.t ALTER COLUMN a SET DEFAULT '{1,2}'::int[];\n" +
		"ALTER TABLE ONLY public.t ALTER COLUMN a SET DEFAULT $q$a,b$q$, OWNER TO bob;\n" +
		"ALTER TABLE public.t OWNER TO bob, ALTER COLUMN a SET DEFAULT ARRAY[1, 2];"
	got, err := Statements(src)
	if err != nil || len(got) != 6 {
		t.Fatal(err, got)
	}
	want := []bool{false, false, false, false, true, true}
	for i, w := range want {
		if got[i].Multi != w {
			t.Errorf("statement %d: Multi=%v, want %v", i, got[i].Multi, w)
		}
	}
}
