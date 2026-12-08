// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The refusals of 14.1 for a table, one at a time, from the facts of the catalog (no database): the ordinary heap table is the only one that is accepted in this increment.
func TestTableSnapshotRefusalsByClass(t *testing.T) {
	ok := tsFacts{Exists: true, Kind: "r", Persistence: "p", Class: tsClassOrdinary}
	if got := ok.refusals("public", "orders"); len(got) != 0 {
		t.Fatalf("an ordinary table is refused: %v", got)
	}
	if ok.planClass("public") != tsClassOrdinary {
		t.Errorf("the class of an ordinary table: %s", ok.planClass("public"))
	}
	for _, tc := range []struct {
		name   string
		schema string
		mod    func(*tsFacts)
		want   problem.Code
		class  string
	}{
		{"a table that is not there", "public", func(f *tsFacts) { f.Exists = false }, problem.NotFound, tsClassOther},
		{"a table of the extension schema", "kingres", func(*tsFacts) {}, problem.TableNotSupported, tsClassOther},
		{"a table of the schema of the snapshots", "kingres_snapshot", func(*tsFacts) {}, problem.TableNotSupported, tsClassOther},
		{"a table of the catalog", "pg_catalog", func(*tsFacts) {}, problem.TableNotSupported, tsClassOther},
		{"a member of an extension", "public", func(f *tsFacts) { f.Extension = true }, problem.TableNotSupported, tsClassOther},
		{"a ledger table", "public", func(f *tsFacts) { f.Ledger = true }, problem.TableIsLedger, tsClassOrdinary},
		{"a view", "public", func(f *tsFacts) { f.Kind = "v" }, problem.TableNotSupported, tsClassOther},
		{"a partition", "public", func(f *tsFacts) { f.IsPartition = true }, problem.TableNotSupported, tsClassOther},
		{"an unlogged table", "public", func(f *tsFacts) { f.Persistence = "u" }, problem.TableNotSupported, tsClassOther},
		{"a distributed table with a columnar bucket", "public", func(f *tsFacts) { f.Kind, f.Class, f.ColumnarLeaves = "p", tsClassDistributed, true }, problem.TableNotSupported, tsClassOther},
		{"a columnar reference table", "public", func(f *tsFacts) { f.Class, f.Method = tsClassReference, "columnar" }, problem.TableNotSupported, tsClassOther},
		{"a user-partitioned distributed table", "public", func(f *tsFacts) { f.Kind, f.Class, f.Nested = "p", tsClassDistributed, true }, problem.TableNotSupported, tsClassOther},
		{"a view of a distributed table's name", "public", func(f *tsFacts) { f.Kind, f.Class = "v", tsClassDistributed }, problem.TableNotSupported, tsClassOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ok
			tc.mod(&f)
			got := f.refusals(tc.schema, "orders")
			if len(got) != 1 || got[0].Code != string(tc.want) || got[0].Detail == "" {
				t.Fatalf("the refusals: %v (want %s)", got, tc.want)
			}
			if c := f.planClass(tc.schema); c != tc.class {
				t.Errorf("the class of the plan: %s (want %s)", c, tc.class)
			}
		})
	}
}

// The reference table and the hash-distributed table (a partitioned table whose partitions are the buckets) are accepted since step 12 is built for them; a distributed table whose
// buckets are partitioned again waits for the cluster test (T18).
func TestTableSnapshotAcceptsTheClusterClasses(t *testing.T) {
	ref := tsFacts{Exists: true, Kind: "r", Persistence: "p", Class: tsClassReference}
	if got := ref.refusals("public", "countries"); len(got) != 0 || ref.planClass("public") != tsClassReference {
		t.Errorf("a reference table: %v, class %s", got, ref.planClass("public"))
	}
	dist := tsFacts{Exists: true, Kind: "p", Persistence: "p", Class: tsClassDistributed, DistColumn: "id", Colocation: 1}
	if got := dist.refusals("public", "orders"); len(got) != 0 || dist.planClass("public") != tsClassDistributed {
		t.Errorf("a distributed table: %v, class %s", got, dist.planClass("public"))
	}
	// a table that the user partitioned (on one node) and a columnar table are ordinary tables of the class, with a layout of their own (14.1, step 14)
	plain := tsFacts{Exists: true, Kind: "p", Persistence: "p", Class: tsClassOrdinary}
	if got := plain.refusals("public", "events"); len(got) != 0 || plain.planClass("public") != tsClassOrdinary || plain.layout() != "partitioned" || !plain.partitionedOrdinary() {
		t.Errorf("a table partitioned by the user: %v, class %s, layout %s", got, plain.planClass("public"), plain.layout())
	}
	col := tsFacts{Exists: true, Kind: "r", Persistence: "p", Class: tsClassOrdinary, Method: "columnar"}
	if got := col.refusals("public", "facts"); len(got) != 0 || col.planClass("public") != tsClassOrdinary || col.layout() != "columnar" || !col.columnar() {
		t.Errorf("a columnar table: %v, class %s, layout %s", got, col.planClass("public"), col.layout())
	}
	if (tsFacts{Kind: "r", Class: tsClassOrdinary}).layout() != "heap" || (tsFacts{Kind: "p", Class: tsClassDistributed}).layout() != "heap" {
		t.Error("a heap table and a distributed table are heap")
	}
	// a columnar partition of a table that the user partitioned does not make the table columnar: the copy is one plain table
	if (tsFacts{Kind: "p", Class: tsClassOrdinary, ColumnarLeaves: true}).columnar() {
		t.Error("a partitioned table with columnar partitions is not a columnar table")
	}
}

// The name of a snapshot table, and the schemas that are never a table's.
func TestTableSnapshotNames(t *testing.T) {
	if got := tableSnapshotName(12, "0123456789ab"); got != "t12_0123456789ab" {
		t.Errorf("the name: %s", got)
	}
	if got := snapshotTableName("t12_0123456789ab"); got != `"kingres_snapshot"."t12_0123456789ab"` {
		t.Errorf("the quoted name: %s", got)
	}
	if got := snapshotTableName(`a"b`); got != `"kingres_snapshot"."a""b"` {
		t.Errorf("a hostile name is quoted: %s", got)
	}
	for _, s := range []string{"kingres", "kingres_cp", "kingres_snapshot", "pg_catalog", "pg_toast", "information_schema"} {
		if !systemSnapshotSchema(s) {
			t.Errorf("%s is not a system schema", s)
		}
	}
	if systemSnapshotSchema("public") || systemSnapshotSchema("shop") {
		t.Error("a schema of a user is a system schema")
	}
}
