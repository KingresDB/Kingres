// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"strings"
	"testing"
)

const structPre = `SET search_path = public;
CREATE TABLE public.orders (id bigint NOT NULL) PARTITION BY RANGE (id);
CREATE TABLE public.orders_p1 PARTITION OF public.orders FOR VALUES FROM (0) TO (10);
CREATE UNIQUE INDEX orders_p1_idx ON public.orders_p1 USING btree (id);
ALTER TABLE ONLY public.orders ADD CONSTRAINT orders_pkey PRIMARY KEY (id);
ALTER TABLE public.orders OWNER TO bob;
ALTER TABLE public.orders REPLICA IDENTITY FULL;
CREATE TABLE sales.items (a int);
CREATE TABLE public.other (a int);
ALTER TABLE ONLY public.other ADD CONSTRAINT o PRIMARY KEY (a);
CREATE SEQUENCE public.s;
`

func TestStructureOfPicksTheTablesOwnStatements(t *testing.T) {
	f, err := StructureOf(structPre, []Table{{Schema: "public", Name: "orders"}, {Schema: "sales", Name: "items"}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := f(Table{Schema: "public", Name: "orders"})
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, s := range got {
		all = append(all, s.SQL)
	}
	j := strings.Join(all, "\n")
	for _, want := range []string{"CREATE TABLE public.orders (", "orders_p1 PARTITION OF", "orders_p1_idx", "ADD CONSTRAINT orders_pkey", "REPLICA IDENTITY FULL"} {
		if !strings.Contains(j, want) {
			t.Errorf("missing %q in\n%s", want, j)
		}
	}
	for _, bad := range []string{"OWNER TO", "other", "SEQUENCE", "SET search_path", "CREATE SCHEMA"} {
		if strings.Contains(j, bad) {
			t.Errorf("kept %q in\n%s", bad, j)
		}
	}
	it, err := f(Table{Schema: "sales", Name: "items"})
	if err != nil || len(it) != 2 || it[0].SQL != `CREATE SCHEMA IF NOT EXISTS "sales"` {
		t.Fatalf("schema statement: %v %q", err, it[0].SQL)
	}
}

func TestStructureOfRefusesATableThatIsNotThere(t *testing.T) {
	f, err := StructureOf(structPre, []Table{{Schema: "public", Name: "gone"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f(Table{Schema: "public", Name: "gone"}); err == nil {
		t.Fatal("an empty structure was returned for a table that is not in the schema")
	}
	if _, err := StructureOf("CREATE TABLE a (", nil); err == nil {
		t.Fatal("an unreadable dump was accepted")
	}
}
