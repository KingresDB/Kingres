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
		{"create", "", ""},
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
