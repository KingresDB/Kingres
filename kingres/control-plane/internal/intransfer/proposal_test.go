// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package intransfer

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

func tbl(schema, name string, size int64, key ...string) SourceTableFacts {
	t := SourceTableFacts{Schema: schema, Name: name, SizeBytes: size, HasKey: len(key) > 0, KeyColumns: key, Persistence: 'p'}
	for _, k := range key {
		t.Columns = append(t.Columns, SourceColumn{Name: k, Type: "bigint", Hashable: true})
	}
	t.Columns = append(t.Columns, SourceColumn{Name: "payload", Type: "text"})
	return t
}

func kindsOf(r []livetransfer.InTableReport) map[string]string {
	m := map[string]string{}
	for _, x := range r {
		m[x.Schema+"."+x.Name] = x.Kind
	}
	return m
}

func TestProposeFollowsTheRulesOfTheDesign(t *testing.T) {
	big := int64(2) << 30
	f := SourceFacts{Tables: []SourceTableFacts{
		tbl("public", "orders", big, "id"),
		tbl("public", "items", big, "order_id"),
		tbl("public", "countries", 1<<20, "id"),
		tbl("public", "bigref", 100<<20, "id"), // referenced but above 64 MiB
		tbl("public", "notes", 1<<20, "id"),
		tbl("public", "nokey", big),
	}, ForeignKeys: []ForeignKey{
		{Table: "public.items", RefTable: "public.orders", Columns: []string{"order_id"}, RefColumns: []string{"id"}},
		{Table: "public.orders", RefTable: "public.countries", Columns: []string{"country"}, RefColumns: []string{"id"}},
		{Table: "public.orders", RefTable: "public.bigref", Columns: []string{"b"}, RefColumns: []string{"id"}},
	}}
	// a key column without an extended hash function is not a distribution column
	f.Tables = append(f.Tables, tbl("public", "geo", big, "id"))
	f.Tables[len(f.Tables)-1].Columns[0].Hashable = false
	rep := Propose(f, 32)
	k := kindsOf(rep)
	want := map[string]string{"public.orders": KindDistributed, "public.items": KindDistributed, "public.countries": KindReference, "public.bigref": KindLocal,
		"public.notes": KindLocal, "public.nokey": KindLocal, "public.geo": KindLocal}
	for n, w := range want {
		if k[n] != w {
			t.Errorf("%s: %s, want %s", n, k[n], w)
		}
	}
	for _, r := range rep {
		if r.Schema+"."+r.Name == "public.items" {
			d := r.Proposal.Distribution
			// items joins orders through the distribution columns (items.order_id -> orders.id): colocated with the smaller name of the group, which is items itself
			if d == nil || d.Column != "order_id" || d.BucketCount != 32 {
				t.Errorf("items: %+v", d)
			}
		}
		if r.Schema+"."+r.Name == "public.orders" {
			if d := r.Proposal.Distribution; d == nil || d.Column != "id" || d.ColocateWith != "public.items" {
				t.Errorf("orders: %+v", d)
			}
		}
	}
}

func TestApplyChoices(t *testing.T) {
	big := int64(2) << 30
	parent := SourceTableFacts{Schema: "public", Name: "p", Partitioned: true, Persistence: 'p'}
	f := SourceFacts{Tables: []SourceTableFacts{tbl("public", "a", big, "id"), tbl("public", "b", 10, "id"), parent}}
	prop := Propose(f, 0)

	// no choices: everything but the partitioned parent
	rep, sel, probs := ApplyChoices(f, prop, nil)
	if len(probs) != 0 || strings.Join(sel, ",") != "public.a,public.b" || rep[2].State != "excluded" {
		t.Errorf("%v %v %+v", sel, probs, rep)
	}
	// choices: one listed table, the others are excluded; a kind is changed
	_, sel, probs = ApplyChoices(f, prop, []livetransfer.InTableChoice{{Schema: "public", Name: "b", Kind: KindReference}})
	if len(probs) != 0 || strings.Join(sel, ",") != "public.b" {
		t.Errorf("%v %v", sel, probs)
	}
	// problems
	_, _, probs = ApplyChoices(f, prop, []livetransfer.InTableChoice{
		{Schema: "public", Name: "zz", Kind: KindLocal},
		{Schema: "public", Name: "a", Kind: KindDistributed},
		{Schema: "public", Name: "b", Kind: "weird"},
	})
	joined := strings.Join(probs, ";")
	for _, w := range []string{"table_unknown: public.zz", "kind_unknown: public.b"} {
		if !strings.Contains(joined, w) {
			t.Errorf("missing %q in %q", w, joined)
		}
	}
	// a distributed table asked for without a column gets the proposal's column
	rep, sel, probs = ApplyChoices(f, prop, []livetransfer.InTableChoice{{Schema: "public", Name: "a"}})
	if len(probs) != 0 || len(sel) != 1 || rep[0].Kind != KindDistributed || rep[0].Proposal.Distribution.Column != "id" {
		t.Errorf("%v %v %+v", sel, probs, rep[0])
	}
	// a colocation with a table that is not distributed is refused
	_, _, probs = ApplyChoices(f, prop, []livetransfer.InTableChoice{
		{Schema: "public", Name: "a", Kind: KindDistributed, Distribution: &livetransfer.InDistribution{Column: "id", ColocateWith: "public.b"}},
		{Schema: "public", Name: "b", Kind: KindLocal}})
	if !strings.Contains(strings.Join(probs, ";"), "colocation_not_distributed: public.a") {
		t.Errorf("%v", probs)
	}
}

func TestBuildInInputAndDigest(t *testing.T) {
	f := SourceFacts{Major: 17, WALLevel: "logical", MaxSlots: 10, MaxSenders: 10, Replication: true, CanLogin: true,
		Tables: []SourceTableFacts{tbl("public", "a", 10, "id")}}
	f.Tables[0].Digest = "d1"
	f.Selected = []string{"public.a"}
	in := inputOf(f)
	in = BuildInInput(in, []string{"public.a"}, BuildParams{CopyWorkers: 2, AllowedExt: []string{"pgcrypto"}, FreeBytes: 1 << 30})
	rep := livetransfer.PreflightIn(in, nil)
	if !rep.CanStart || len(rep.Digest) != 64 {
		t.Fatalf("%+v", rep)
	}
	// what changes by itself between two readings does not change the digest; a structure change does
	in2 := in
	in2.UsedSlots, in2.FreeBytes = 3, 5
	in2.Tables = append([]livetransfer.SourceTable(nil), in.Tables...)
	in2.Tables[0].SizeBytes = 999
	if in2.Digest() != in.Digest() {
		t.Error("volatile numbers changed the digest")
	}
	in3 := BuildInInput(in, []string{"public.a"}, BuildParams{CopyWorkers: 2, AllowedExt: []string{"pgcrypto"}})
	in3.StructureDigests = map[string]string{"public.a": "d2"}
	if in3.Digest() == in.Digest() {
		t.Error("a structure change left the digest")
	}
}

func TestStructureAsTheStreamDescribesIt(t *testing.T) {
	tb := SourceTableFacts{Schema: "s", Name: "t", HasKey: true, KeyColumns: []string{"b", "a"}, Columns: []SourceColumn{
		{Name: "a", Type: "integer"}, {Name: "g", Type: "integer", Generated: true}, {Name: "b", Type: "text"}, {Name: "c", Type: "text"}}}
	st := structureOf(tb, false)
	if len(st.Columns) != 3 || st.Columns[1].Name != "b" || st.Columns[1].Ordinal != 2 {
		t.Fatalf("%+v", st.Columns)
	}
	// the key is numbered in column order, as pgnative does for the columns that the Relation message flags
	if st.Columns[0].KeyOrdinal != 1 || st.Columns[1].KeyOrdinal != 2 || st.Columns[2].KeyOrdinal != 0 {
		t.Errorf("%+v", st.Columns)
	}
}

func TestApplyChoicesLedgerMode(t *testing.T) {
	f := SourceFacts{Tables: []SourceTableFacts{tbl("public", "a", 10, "id"), tbl("public", "b", 10, "id")}}
	prop := Propose(f, 0)
	rep, sel, probs := ApplyChoices(f, prop, []livetransfer.InTableChoice{
		{Schema: "public", Name: "a", Kind: KindLocal, Ledger: livetransfer.LedgerAppendOnly},
		{Schema: "public", Name: "b", Kind: KindLocal, Ledger: "sealed"}})
	if strings.Join(sel, ",") != "public.a" || len(probs) != 1 || !strings.Contains(probs[0], "ledger_mode_unknown: public.b") {
		t.Fatalf("%v %v", sel, probs)
	}
	if rep[0].Proposal == nil || rep[0].Proposal.Ledger != livetransfer.LedgerAppendOnly {
		t.Errorf("%+v", rep[0].Proposal)
	}
	in := BuildInInput(livetransfer.InInput{}, sel, BuildParams{Ledger: map[string]string{"public.a": livetransfer.LedgerAppendOnly}})
	if in.Ledger["public.a"] != livetransfer.LedgerAppendOnly {
		t.Errorf("%+v", in.Ledger)
	}
}

// A distribution column that is not a column of the key is refused with the choice, in the preview, and not later when the cluster makes the table (SQLSTATE 42P16, console bug B5 of 0.5.4).
func TestApplyChoicesRefusesADistributionColumnOutsideTheKey(t *testing.T) {
	items := tbl("public", "items", 10, "id")
	items.Columns = append(items.Columns, SourceColumn{Name: "sku", Type: "bigint", Hashable: true})
	f := SourceFacts{Tables: []SourceTableFacts{items}}
	prop := Propose(f, 0)
	if kc := prop[0].KeyColumns; len(kc) != 1 || kc[0] != "id" {
		t.Fatalf("the report does not carry the key columns: %v", kc)
	}
	_, sel, probs := ApplyChoices(f, prop, []livetransfer.InTableChoice{{Schema: "public", Name: "items", Kind: KindDistributed, Distribution: &livetransfer.InDistribution{Column: "sku"}}})
	if len(sel) != 0 || strings.Join(probs, ";") != "distribution_column_not_in_key: public.items" {
		t.Errorf("%v %v", sel, probs)
	}
	_, sel, probs = ApplyChoices(f, prop, []livetransfer.InTableChoice{{Schema: "public", Name: "items", Kind: KindDistributed, Distribution: &livetransfer.InDistribution{Column: "id"}}})
	if len(probs) != 0 || len(sel) != 1 {
		t.Errorf("a column of the key is refused: %v %v", sel, probs)
	}
}
