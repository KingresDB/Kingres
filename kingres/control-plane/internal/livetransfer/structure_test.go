// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"strings"
	"testing"
)

// The fixture is split as pg_dump splits it: the tables, the sequences and the owners are pre-data; the primary keys, the unique constraints, the indexes, the foreign
// keys and the replica identity are post-data (internal/dumpnorm/testdata/pg18 shows the same).
const structPre = `SET search_path = public;
CREATE TABLE public.orders (id bigint NOT NULL) PARTITION BY RANGE (id);
CREATE TABLE public.orders_p1 PARTITION OF public.orders FOR VALUES FROM (0) TO (10);
ALTER TABLE public.orders OWNER TO bob;
CREATE TABLE sales.items (a int NOT NULL);
CREATE TABLE public.other (a int NOT NULL);
CREATE TABLE public.noid (a int);
CREATE TABLE public.byindex (a int NOT NULL);
CREATE SEQUENCE public.s;
`

const structPost = `ALTER TABLE ONLY public.orders ADD CONSTRAINT orders_pkey PRIMARY KEY (id);
ALTER TABLE ONLY public.orders_p1 ADD CONSTRAINT orders_p1_pkey PRIMARY KEY (id);
CREATE UNIQUE INDEX orders_p1_idx ON public.orders_p1 USING btree (id);
ALTER TABLE ONLY sales.items ADD CONSTRAINT items_u UNIQUE (a);
ALTER TABLE ONLY public.orders ADD CONSTRAINT orders_fk FOREIGN KEY (id) REFERENCES public.other (a);
ALTER TABLE ONLY public.orders ADD CONSTRAINT orders_chk CHECK (id > 0);
ALTER TABLE ONLY public.other ADD CONSTRAINT o PRIMARY KEY (a);
CREATE UNIQUE INDEX byindex_a ON public.byindex USING btree (a);
ALTER TABLE public.byindex REPLICA IDENTITY USING INDEX byindex_a;
ALTER TABLE public.orders OWNER TO bob;
`

func structJoined(t *testing.T, f func(Table) ([]Stmt, error), tb Table) string {
	t.Helper()
	got, err := f(tb)
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, s := range got {
		all = append(all, s.SQL)
	}
	return strings.Join(all, "\n")
}

func TestStructureOfPicksTheTablesOwnStatementsFromPreAndPostData(t *testing.T) {
	f, err := StructureOf(structPre, structPost, []Table{{Schema: "public", Name: "orders"}, {Schema: "sales", Name: "items"}})
	if err != nil {
		t.Fatal(err)
	}
	j := structJoined(t, f, Table{Schema: "public", Name: "orders"})
	for _, want := range []string{"CREATE TABLE public.orders (", "orders_p1 PARTITION OF", "orders_p1_idx", "ADD CONSTRAINT orders_pkey", "ADD CONSTRAINT orders_p1_pkey"} {
		if !strings.Contains(j, want) {
			t.Errorf("missing %q in\n%s", want, j)
		}
	}
	// the table comes before its constraint, as in the dump
	if strings.Index(j, "CREATE TABLE public.orders (") > strings.Index(j, "ADD CONSTRAINT orders_pkey") {
		t.Errorf("the constraint comes before the table:\n%s", j)
	}
	for _, bad := range []string{"OWNER TO", "other", "SEQUENCE", "SET search_path", "CREATE SCHEMA", "FOREIGN KEY", "CHECK"} {
		if strings.Contains(j, bad) {
			t.Errorf("kept %q in\n%s", bad, j)
		}
	}
	it, err := f(Table{Schema: "sales", Name: "items"})
	if err != nil || len(it) != 3 || it[0].SQL != `CREATE SCHEMA IF NOT EXISTS "sales"` || !strings.Contains(it[2].SQL, "UNIQUE") {
		t.Fatalf("schema statement: %v %+v", err, it)
	}
}

func TestStructureOfRefusesATableThatIsNotThere(t *testing.T) {
	f, err := StructureOf(structPre, structPost, []Table{{Schema: "public", Name: "gone"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f(Table{Schema: "public", Name: "gone"}); err == nil {
		t.Fatal("an empty structure was returned for a table that is not in the schema")
	}
	if _, err := StructureOf("CREATE TABLE a (", "", nil); err == nil {
		t.Fatal("an unreadable dump was accepted")
	}
	if _, err := StructureOf(structPre, "ALTER TABLE a (", nil); err == nil {
		t.Fatal("an unreadable post-data was accepted")
	}
}

func TestTheIdentityThatTheStructureCarriesIsReadFromPostDataToo(t *testing.T) {
	tabs := []Table{{Schema: "public", Name: "orders"}, {Schema: "public", Name: "other"}, {Schema: "public", Name: "byindex"}, {Schema: "public", Name: "noid"}, {Schema: "sales", Name: "items"}}
	got, err := IdentityCarried(structPre, structPost, tabs)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"public.orders", "public.other", "public.byindex"} {
		if !got[name] {
			t.Errorf("%s has an identity on the target and is not listed", name)
		}
	}
	// a unique constraint alone is not an identity (the default identity is the primary key), and a table with nothing has none
	for _, name := range []string{"public.noid", "sales.items"} {
		if got[name] {
			t.Errorf("%s was listed as carrying an identity", name)
		}
	}
	// pre-data alone carries none: the shape that the review found
	only, err := IdentityCarried(structPre, "", tabs)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range only {
		if v {
			t.Errorf("pre-data alone carries an identity for %s", k)
		}
	}
	// a partitioned table whose partition has none is not carried even if a sibling has
	half := "ALTER TABLE ONLY public.orders_p1 ADD CONSTRAINT p PRIMARY KEY (id);"
	pre := "CREATE TABLE public.orders (id bigint NOT NULL) PARTITION BY RANGE (id);\nCREATE TABLE public.orders_p1 PARTITION OF public.orders FOR VALUES FROM (0) TO (10);\nCREATE TABLE public.orders_p2 PARTITION OF public.orders FOR VALUES FROM (10) TO (20);\n"
	g2, _ := IdentityCarried(pre, half, tabs[:1])
	if g2["public.orders"] {
		t.Error("a table with a partition without an identity was carried")
	}
	g3, _ := IdentityCarried(pre, half+"\nALTER TABLE ONLY public.orders_p2 ADD CONSTRAINT p2 PRIMARY KEY (id);", tabs[:1])
	if !g3["public.orders"] {
		t.Error("a table whose partitions all have a primary key was not carried")
	}
}
