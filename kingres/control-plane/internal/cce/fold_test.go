// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cce

import (
	"errors"
	"testing"
)

func foldStruct(names ...string) *Structure {
	s := &Structure{ID: 1, Table: TableName{Schema: "SRC", Name: "ORDERS"}}
	for i, n := range names {
		s.Columns = append(s.Columns, Column{Name: n, Ordinal: i + 1, SourceType: "VARCHAR", Length: 10})
	}
	return s
}

// Owner decision of 2026-12-14: an upper case Oracle or Db2 column name is folded to lower case, a mixed case name stays, the other kinds keep every name.
func TestUpperCaseColumnNamesOfOracleAndDb2AreFolded(t *testing.T) {
	for _, k := range []Kind{KindOracle, KindDB2} {
		out, err := FoldColumnNames(k, "lower", foldStruct("ID", "ORDER_ID", "OrderId", "tenant", "C1"))
		if err != nil {
			t.Fatal(k, err)
		}
		want := []string{"id", "order_id", "OrderId", "tenant", "c1"}
		for i, c := range out.Columns {
			if c.Name != want[i] {
				t.Fatalf("%s column %d: %q want %q", k, i, c.Name, want[i])
			}
		}
		if out.Columns[0].SourceName != "ID" || out.Columns[2].SourceName != "" || out.Columns[2].Source() != "OrderId" || out.Columns[0].Source() != "ID" {
			t.Fatalf("the source names are kept: %#v", out.Columns)
		}
	}
	in := foldStruct("ID")
	if _, _ = FoldColumnNames(KindOracle, "lower", in); in.Columns[0].Name != "ID" {
		t.Fatal("the structure of the caller is not changed")
	}
	for _, k := range []Kind{KindMySQL, KindMariaDB, KindSQLServer, KindPostgres} {
		out, _ := FoldColumnNames(k, "lower", foldStruct("ID", "Name"))
		if out.Columns[0].Name != "ID" || out.Columns[0].SourceName != "" {
			t.Fatalf("%s keeps its names", k)
		}
	}
	if out, _ := FoldColumnNames(KindOracle, "exact", foldStruct("ID")); out.Columns[0].Name != "ID" {
		t.Fatal("nameCase exact keeps the names")
	}
}

func TestTwoColumnsOfOneNameAfterTheFoldingAreRefused(t *testing.T) {
	_, err := FoldColumnNames(KindOracle, "lower", foldStruct("ID", "id"))
	var c *ColumnCollision
	if !errors.As(err, &c) || c.Table != "SRC.ORDERS" || len(c.Columns) != 2 || c.Columns[0] != "ID" || c.Columns[1] != "id" || c.Target != "id" {
		t.Fatalf("%v", err)
	}
	if _, err := FoldColumnNames(KindDB2, "lower", foldStruct("ID", "Id")); err != nil {
		t.Fatalf("a mixed case name does not fold, so it does not collide: %v", err)
	}
	if _, err := FoldColumnNames(KindOracle, "exact", foldStruct("ID", "id")); err != nil {
		t.Fatalf("nothing is folded under exact: %v", err)
	}
}

// The structure hash is made from the names at the source, so folding never makes a structure look changed, and a renamed column still does.
func TestTheStructureHashUsesTheSourceNames(t *testing.T) {
	a, _ := FoldColumnNames(KindOracle, "lower", foldStruct("ID", "V"))
	b, _ := FoldColumnNames(KindOracle, "lower", foldStruct("ID", "V"))
	if a.Digest() != b.Digest() {
		t.Fatal("the same source structure folds to the same hash")
	}
	if a.Digest() != foldStruct("ID", "V").Digest() {
		t.Fatal("the hash of the folded structure is the hash of the source names")
	}
	c, _ := FoldColumnNames(KindOracle, "lower", foldStruct("ID", "W"))
	if a.Digest() == c.Digest() {
		t.Fatal("a renamed column is a change")
	}
}
