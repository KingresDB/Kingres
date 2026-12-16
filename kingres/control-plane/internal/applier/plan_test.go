// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package applier

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

func tbl(path Path) *Table {
	return &Table{Schema: "public", Name: "t", Path: path, Types: []string{"bigint", "text", "text"}, Structure: &cce.Structure{ID: 1, Table: cce.TableName{Schema: "public", Name: "t"},
		Columns: []cce.Column{{Name: "id", Ordinal: 1, KeyOrdinal: 1}, {Name: "a", Ordinal: 2}, {Name: "b", Ordinal: 3}}}}
}

func row(id, a, b string) cce.Row {
	r := cce.Row{cce.T(id), cce.T(a), cce.T(b)}
	if a == "?" {
		r[1] = cce.U
	}
	if b == "?" {
		r[2] = cce.U
	}
	return r
}

func txn(evs ...cce.Event) *cce.Txn {
	for i := range evs {
		evs[i].Ord, evs[i].StructureID = i, 1
	}
	return &cce.Txn{Events: evs, Final: true}
}

func kinds(ss []Stmt) string {
	var b strings.Builder
	for _, s := range ss {
		b.WriteByte(s.Kind)
	}
	return b.String()
}

func TestNetEffect(t *testing.T) {
	p := &Planner{Tables: map[int]*Table{1: tbl(PathNet)}}
	ss, err := p.Plan([]*cce.Txn{
		txn(cce.Event{Op: cce.OpInsert, After: row("1", "a", "b")}, cce.Event{Op: cce.OpUpdate, After: row("1", "a2", "b")}, cce.Event{Op: cce.OpInsert, After: row("2", "x", "y")}),
		txn(cce.Event{Op: cce.OpDelete, Before: row("2", "x", "y")}, cce.Event{Op: cce.OpUpdate, After: row("3", "u", "v")}, cce.Event{Op: cce.OpUpdate, After: row("3", "u2", "v")}, cce.Event{Op: cce.OpDelete, Before: row("4", "", "")}),
	})
	if err != nil {
		t.Fatal(err)
	}
	// key 1: insert (a2); key 2: came and went; key 3: replace; key 4: delete -> one delete of 3 and 4, one insert of 1 and 3
	if got := kinds(ss); got != "dc" {
		t.Fatalf("statements %q, wanted dc: %+v", got, ss)
	}
	if ss[0].Rows != 2 || ss[1].Rows != 2 {
		t.Fatalf("rows %d %d", ss[0].Rows, ss[1].Rows)
	}
	ins := ss[1].Args[1].([]*string)
	if *ins[0] != "a2" || *ins[1] != "u2" {
		t.Fatalf("the insert carries the end state: %v %v", *ins[0], *ins[1])
	}
}

func TestPartialUpdateKeepsRow(t *testing.T) {
	p := &Planner{Tables: map[int]*Table{1: tbl(PathNet)}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpUpdate, After: row("5", "new", "?")})})
	if err != nil {
		t.Fatal(err)
	}
	if kinds(ss) != "u" || !strings.Contains(ss[0].SQL, `"a" = $1`) || strings.Contains(ss[0].SQL, `"b" =`) {
		t.Fatalf("a partial update is a one-row UPDATE of the columns sent: %+v", ss)
	}
}

func TestInsertThenPartialUpdateOverlays(t *testing.T) {
	p := &Planner{Tables: map[int]*Table{1: tbl(PathNet)}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpInsert, After: row("5", "a", "b")}, cce.Event{Op: cce.OpUpdate, After: row("5", "A", "?")})})
	if err != nil || kinds(ss) != "c" {
		t.Fatalf("%v %+v", err, ss)
	}
	if *ss[0].Args[1].([]*string)[0] != "A" || *ss[0].Args[2].([]*string)[0] != "b" {
		t.Fatalf("overlay")
	}
}

func TestKeyChange(t *testing.T) {
	p := &Planner{Tables: map[int]*Table{1: tbl(PathNet)}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpUpdate, Before: row("1", "a", "b"), After: row("9", "a", "b")})})
	if err != nil || kinds(ss) != "dc" {
		t.Fatalf("%v %+v", err, ss)
	}
}

func TestRowwiseKeepsOrderAndUpdates(t *testing.T) {
	p := &Planner{Tables: map[int]*Table{1: tbl(PathRowwise)}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpInsert, After: row("1", "a", "b")}, cce.Event{Op: cce.OpInsert, After: row("2", "a", "b")}, cce.Event{Op: cce.OpUpdate, After: row("1", "z", "b")},
		cce.Event{Op: cce.OpDelete, Before: row("2", "", "")}, cce.Event{Op: cce.OpInsert, After: row("2", "again", "b")})})
	if err != nil || kinds(ss) != "cudc" {
		t.Fatalf("%v %q", err, kinds(ss))
	}
}

func TestRowwiseRunSplitsAtRepeatedKey(t *testing.T) {
	p := &Planner{Tables: map[int]*Table{1: tbl(PathRowwise)}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpDelete, Before: row("1", "", "")}, cce.Event{Op: cce.OpInsert, After: row("1", "a", "b")}, cce.Event{Op: cce.OpInsert, After: row("1", "a", "b")})})
	if err != nil || kinds(ss) != "dcc" {
		t.Fatalf("%v %q", err, kinds(ss))
	}
}

func TestErrors(t *testing.T) {
	p := &Planner{Tables: map[int]*Table{1: tbl(PathNet)}}
	if _, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpInsert, After: row("1", "a", "b")}, cce.Event{Op: cce.OpInsert, After: row("1", "a", "b")})}); err == nil {
		t.Fatal("a key inserted twice must be an anomaly")
	}
	if _, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpDelete, Before: row("1", "", "")}, cce.Event{Op: cce.OpUpdate, After: row("1", "a", "b")})}); err == nil {
		t.Fatal("an update after a delete must be row_missing")
	}
	p2 := &Planner{Tables: map[int]*Table{1: {Schema: "p", Name: "n", Types: []string{"int"}, Structure: &cce.Structure{Columns: []cce.Column{{Name: "x"}}}}}}
	if _, err := p2.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpDelete, Before: cce.Row{cce.T("1")}})}); err == nil {
		t.Fatal("a table without a key")
	}
}

func TestCompositeKeyAndHostileNames(t *testing.T) {
	tb := &Table{Schema: `s"x`, Name: "t; drop", Types: []string{"int", "int", "text"}, Structure: &cce.Structure{ID: 1, Columns: []cce.Column{{Name: "a", KeyOrdinal: 1}, {Name: `b"c`, KeyOrdinal: 2}, {Name: "v"}}}}
	p := &Planner{Tables: map[int]*Table{1: tb}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpDelete, Before: cce.Row{cce.T("1"), cce.T("2"), cce.N}})})
	if err != nil || !strings.Contains(ss[0].SQL, `"b""c" = $2::int`) || !strings.Contains(ss[0].SQL, `"s""x"."t; drop"`) {
		t.Fatalf("%v %+v", err, ss)
	}
}

func TestChoosePath(t *testing.T) {
	cases := []struct {
		f    TargetFacts
		want Path
		why  string
		ref  bool
	}{
		{TargetFacts{}, PathNet, "no_dependency_on_the_row", false},
		{TargetFacts{ReferencedByForeignKey: true}, PathRowwise, "referenced_by_foreign_key", false},
		{TargetFacts{HasUserTriggers: true}, PathRowwise, "user_triggers", false},
		{TargetFacts{Ledger: true}, PathRowwise, "ledger_table", false},
		{TargetFacts{ExtraColumns: true}, PathRowwise, "target_has_extra_columns", false},
		{TargetFacts{AppendOnly: true}, PathRowwise, "append_only_table", true},
	}
	for _, c := range cases {
		if g := ChoosePath(c.f); g.Path != c.want || g.Reason != c.why || g.Refused != c.ref {
			t.Errorf("%+v: %+v", c.f, g)
		}
	}
}

func TestSkipThroughDropsWhatTheCopyHas(t *testing.T) {
	tb := tbl(PathNet)
	tb.SkipThrough = cce.LSNOrder(0x20)
	p := &Planner{Tables: map[int]*Table{1: tb}}
	old := txn(cce.Event{Op: cce.OpInsert, After: row("1", "a", "b")})
	old.Position = cce.PostgresPosition(0x20) // at the copy position: in the copy already
	newer := txn(cce.Event{Op: cce.OpInsert, After: row("2", "a", "b")})
	newer.Position = cce.PostgresPosition(0x21)
	ss, err := p.Plan([]*cce.Txn{old, newer})
	if err != nil || len(ss) != 1 || ss[0].Rows != 1 {
		t.Fatalf("%+v %v", ss, err)
	}
	if *ss[0].Args[0].([]*string)[0] != "2" {
		t.Fatalf("the wrong row survived: %v", ss[0].Args)
	}
}

func TestKeylessTableIsInsertOnly(t *testing.T) {
	nk := tbl(PathNet)
	nk.Structure.Columns[0].KeyOrdinal = 0
	p := &Planner{Tables: map[int]*Table{1: nk}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpInsert, After: row("1", "a", "b")}, cce.Event{Op: cce.OpInsert, After: row("1", "a", "b")})})
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(ss); got != "cc" {
		t.Fatalf("statements %q, wanted cc", got)
	}
	_, err = p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpUpdate, After: row("1", "a2", "b")})})
	if !errors.Is(err, ErrNoKey) {
		t.Fatalf("an update of a keyless table must stop the applier, got %v", err)
	}
}

// A reference table is written on every node, where a value converted through its text form is refused: its insert is a VALUES list of typed parameters.
func TestReferenceTableInsertIsATypedValuesList(t *testing.T) {
	tb := tbl(PathNet)
	tb.Values = true
	p := &Planner{Tables: map[int]*Table{1: tb}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpInsert, After: row("1", "a", "b")}, cce.Event{Op: cce.OpInsert, After: row("2", "x", "y")})})
	if err != nil {
		t.Fatal(err)
	}
	if kinds(ss) != "c" || strings.Contains(ss[0].SQL, "unnest") || !strings.Contains(ss[0].SQL, "VALUES ($1::bigint, $2::text, $3::text), ($4::bigint, $5::text, $6::text)") {
		t.Fatalf("the insert of a reference table: %+v", ss)
	}
	if len(ss[0].Args) != 6 || ss[0].Rows != 2 {
		t.Fatalf("args %d rows %d", len(ss[0].Args), ss[0].Rows)
	}
}

func TestTypeOKAcceptsQuotedUserTypesAndRefusesWhatCouldEscape(t *testing.T) {
	for _, ok := range []string{"bigint", "numeric(10,2)", "character varying(20)", "timestamp(3) with time zone", "integer[]", "public.mood", `public."MyEnum"`, `"char"`, `"MyType"[]`, `public."My Type"`} {
		if !typeOK(ok) {
			t.Errorf("%q is a type that can be written", ok)
		}
	}
	for _, bad := range []string{"", "text; drop table x", "text -- c", `"unclosed`, `"a""b"`, `""`, `"a;b"`, `"a(b)"`, "text)", "int'"} {
		if typeOK(bad) {
			t.Errorf("%q must not be written into a cast", bad)
		}
	}
}

func TestPlanWritesAColumnOfAQuotedUserType(t *testing.T) {
	tb := tbl(PathNet)
	tb.Types = []string{"bigint", `public."MyEnum"`, `"char"`}
	p := &Planner{Tables: map[int]*Table{1: tb}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpInsert, After: row("1", "a", "b")})})
	if err != nil || kinds(ss) != "c" || !strings.Contains(ss[0].SQL, `public."MyEnum"`) {
		t.Fatalf("a quoted user type is a type like another: %v %+v", err, ss)
	}
}

// The incremental snapshot sends the chunks of a table under a copy of its structure: the statements of the table keep the order of the source, so a chunk row of a key that
// the stream moved afterwards is not written back after the move.
func TestTwoStructuresOfOneTableKeepTheOrderOfTheSource(t *testing.T) {
	chunk := tbl(PathNet)
	chunk.Structure.ID = 2
	p := &Planner{Tables: map[int]*Table{1: tbl(PathNet), 2: chunk}}
	on := func(id int, ev cce.Event) *cce.Txn { tx := txn(ev); tx.Events[0].StructureID = id; return tx }
	ss, err := p.Plan([]*cce.Txn{
		on(1, cce.Event{Op: cce.OpUpdate, After: row("5", "x", "y")}),
		on(2, cce.Event{Op: cce.OpRead, After: row("457", "a", "b")}),
		on(1, cce.Event{Op: cce.OpUpdate, Before: row("457", "?", "?"), After: row("50457", "a", "b")}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(ss); got != "dcdcdc" {
		t.Fatalf("statements %q, wanted dcdcdc (the replace of the stream, the chunk row, the move of the key): %+v", got, ss)
	}
	last := ss[len(ss)-2]
	if last.Kind != 'd' || len(last.Args) == 0 || !strings.Contains(strings.Join(argText(last.Args), " "), "457") {
		t.Fatalf("the statement before the last insert must delete 457: %+v", last)
	}
}

func argText(a []any) []string {
	var out []string
	for _, v := range a {
		switch x := v.(type) {
		case []string:
			out = append(out, x...)
		case string:
			out = append(out, x)
		default:
			out = append(out, fmt.Sprint(x))
		}
	}
	return out
}
