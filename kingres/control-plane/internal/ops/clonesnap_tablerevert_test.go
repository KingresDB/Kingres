// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The checks of 15.2 for a snapshot and a table, one at a time, from the facts of the catalog (no database).

func readyRow(rows int64) tableSnapshotRow {
	r := tableSnapshotRow{signature: "sig", oid: 100}
	r.ID, r.State, r.TableClass, r.Rows, r.SnapshotTable = 7, clonesnap.SnapshotReady, tsClassOrdinary, &rows, "t7_0123456789ab"
	return r
}

func goodView() trView {
	f := tsFacts{Exists: true, Oid: 100, Kind: "r", Persistence: "p", Class: tsClassOrdinary, Signature: "sig"}
	sf := tsFacts{Exists: true, Oid: 200, Kind: "r", Persistence: "p", Class: tsClassOrdinary}
	return trView{f: f, sf: sf}
}

func codesOf(r []string) string { return strings.Join(r, ",") }

func refusalCodes(schema, table string, row tableSnapshotRow, v trView, ack []string) string {
	var out []string
	for _, n := range tableRevertRefusals(schema, table, row, v, ack) {
		out = append(out, n.Code)
	}
	return codesOf(out)
}

func TestTableRevertRefusals(t *testing.T) {
	if got := refusalCodes("public", "orders", readyRow(10), goodView(), nil); got != "" {
		t.Fatalf("a snapshot of a table that is as it was is refused: %s", got)
	}
	for _, tc := range []struct {
		name string
		mod  func(*tableSnapshotRow, *trView)
		ack  []string
		want string
	}{
		{"a snapshot that is still being made", func(r *tableSnapshotRow, _ *trView) { r.State = clonesnap.SnapshotCreating }, nil, "snapshot_not_ready"},
		{"a failed snapshot", func(r *tableSnapshotRow, _ *trView) { r.State = clonesnap.SnapshotFailed }, nil, "snapshot_not_ready"},
		{"a snapshot whose table is gone", func(_ *tableSnapshotRow, v *trView) { v.sf.Exists = false }, nil, "snapshot_not_ready"},
		{"a snapshot with no row count", func(r *tableSnapshotRow, _ *trView) { r.Rows = nil }, nil, "snapshot_not_ready"},
		{"a table that is gone", func(_ *tableSnapshotRow, v *trView) { v.f.Exists = false }, nil, "table_changed"},
		{"a ledger table", func(_ *tableSnapshotRow, v *trView) { v.f.Ledger = true }, nil, "table_is_ledger"},
		{"a table that became unlogged", func(_ *tableSnapshotRow, v *trView) { v.f.Persistence = "u" }, nil, "table_not_supported"},
		{"a table that became a distributed one", func(_ *tableSnapshotRow, v *trView) { v.f.Kind, v.f.Class = "p", tsClassDistributed }, nil, "table_changed"},
		{"a column that was added", func(_ *tableSnapshotRow, v *trView) { v.f.Signature = "other" }, nil, "table_changed"},
		{"a table that was made again", func(_ *tableSnapshotRow, v *trView) { v.f.Oid = 101 }, nil, "table_changed"},
		{"a table that was made again and acknowledged", func(_ *tableSnapshotRow, v *trView) { v.f.Oid = 101 }, []string{clonesnap.AckTableReplaced}, ""},
		{"a table that a foreign key points to", func(_ *tableSnapshotRow, v *trView) { v.referenced = []string{"public.items"} }, nil, "table_referenced"},
		{"a trigger", func(_ *tableSnapshotRow, v *trView) { v.triggers = 1 }, nil, "table_has_code"},
		{"a rule", func(_ *tableSnapshotRow, v *trView) { v.rules = 1 }, nil, "table_has_code"},
		{"a domain of a role that is not a superuser", func(_ *tableSnapshotRow, v *trView) { v.reach = "function public.chk" }, nil, "table_has_code"},
		{"a snapshot table that left the colocation group", func(r *tableSnapshotRow, v *trView) {
			r.TableClass = tsClassDistributed
			v.f.Kind, v.f.Class, v.f.Colocation = "p", tsClassDistributed, 5
			v.sf.Kind, v.sf.Class, v.sf.Colocation = "p", tsClassDistributed, 6
		}, nil, "layout_changed"},
		{"a distributed snapshot table that is in the group", func(r *tableSnapshotRow, v *trView) {
			r.TableClass = tsClassDistributed
			v.f.Kind, v.f.Class, v.f.Colocation = "p", tsClassDistributed, 5
			v.sf.Kind, v.sf.Class, v.sf.Colocation = "p", tsClassDistributed, 5
		}, nil, ""},
		{"a reference snapshot table that is not a reference table", func(r *tableSnapshotRow, v *trView) {
			r.TableClass = tsClassReference
			v.f.Class = tsClassReference
		}, nil, "layout_changed"},
		{"a distributed table that the user partitioned", func(_ *tableSnapshotRow, v *trView) { v.f.Kind, v.f.Class, v.f.Nested = "p", tsClassDistributed, true }, nil, "table_not_supported"},
		{"a table that the user partitioned, on one node", func(_ *tableSnapshotRow, v *trView) { v.f.Kind = "p" }, nil, ""},
	} {
		row, v := readyRow(10), goodView()
		tc.mod(&row, &v)
		if got := refusalCodes("public", "orders", row, v, tc.ack); !strings.HasPrefix(got, tc.want) || (tc.want == "" && got != "") {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// What changed in the columns is named: added, dropped and retyped.
func TestColumnDiff(t *testing.T) {
	was := []trColumn{{Name: "id", Type: "integer"}, {Name: "note", Type: "text"}, {Name: "gone", Type: "date"}}
	now := []trColumn{{Name: "id", Type: "bigint"}, {Name: "note", Type: "text"}, {Name: "extra", Type: "integer"}}
	got := strings.Join(columnDiff(was, now), "; ")
	for _, want := range []string{"added column extra", "column id was integer and is bigint", "dropped column gone"} {
		if !strings.Contains(got, want) {
			t.Errorf("the difference lacks %q: %s", want, got)
		}
	}
	if d := columnDiff(was, was); len(d) != 0 {
		t.Errorf("no difference: %v", d)
	}
}

// The statements are made from the columns of the table: the kept copy has every column, the reload none that is generated, and an identity column that is always generated
// needs OVERRIDING SYSTEM VALUE.
func TestBuildReloadSQL(t *testing.T) {
	in := tableRevertInput{Schema: "public", Table: "my orders", KeepBefore: true, Before: 9, BeforeNonce: "0123456789ab"}
	q := buildReloadSQL(in, "t7_0123456789ab", []trColumn{{Name: "id", Identity: true}, {Name: "Note"}, {Name: "total", Generated: true}})
	if q.src != `"public"."my orders"` || q.snap != `"kingres_snapshot"."t7_0123456789ab"` || q.before != `"kingres_snapshot"."t9_0123456789ab"` {
		t.Errorf("the names: %+v", q)
	}
	if q.keep != `"id", "Note", "total"` || q.load != `"id", "Note"` || q.overriding != " OVERRIDING SYSTEM VALUE" {
		t.Errorf("the columns: %+v", q)
	}
	in.KeepBefore = false
	if q = buildReloadSQL(in, "t7_0123456789ab", []trColumn{{Name: "id"}}); q.before != "" || q.overriding != "" {
		t.Errorf("no kept copy, no identity: %+v", q)
	}
}

// The error of a statement of the transaction is the error of the task: a constraint that the old rows violate stops the going back for good, a hold that ran out stops it with the
// table as it was, and the rest may be tried again because the transaction rolled back.
func TestReloadError(t *testing.T) {
	var ce *closureError
	err := reloadError(&pgconn.PgError{Code: "23503", Message: "insert or update violates foreign key constraint"}, false, 600)
	if !errors.As(err, &ce) || ce.code != problem.RestoreViolatesConstraints || ce.retry {
		t.Errorf("a violated constraint: %v", err)
	}
	err = reloadError(&pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}, true, 600)
	if !errors.As(err, &ce) || ce.retry || !strings.Contains(ce.msg, "600") || !strings.Contains(ce.msg, "as it was") {
		t.Errorf("a hold that ran out: %v", err)
	}
	err = reloadError(errors.New("connection reset"), false, 600)
	if !errors.As(err, &ce) || !ce.retry {
		t.Errorf("another error is tried again: %v", err)
	}
	if !lockBusy(&pgconn.PgError{Code: "55P03"}) || lockBusy(errors.New("x")) || lockBusy(&pgconn.PgError{Code: "23505"}) {
		t.Error("the busy lock is lock_not_available and nothing else")
	}
}

// The estimate of the hold: the copy and the kept copy at the assumed speed of the class, and the table over the limit is refused with the way out.
func TestReloadEstimateAndTheHoldLimit(t *testing.T) {
	const mib = int64(1 << 20)
	if got := reloadEstimateSeconds(100*mib, tsClassOrdinary, false, 0); got != 2 {
		t.Errorf("100 MiB on one node: %d", got)
	}
	if got := reloadEstimateSeconds(100*mib, tsClassOrdinary, true, 0); got != 3 {
		t.Errorf("the kept copy doubles the copy: %d", got)
	}
	if a, b := reloadEstimateSeconds(1000*mib, tsClassOrdinary, false, 0), reloadEstimateSeconds(1000*mib, tsClassDistributed, false, 0); b <= a {
		t.Errorf("a cluster is slower: %d %d", a, b)
	}
	if lockHoldRefusal(600, 600) != nil || lockHoldRefusal(1000, 0) != nil {
		t.Error("a hold at the limit, or no limit, is not refused")
	}
	if r := lockHoldRefusal(601, 600); r == nil || r.Code != string(problem.SnapshotLimit) || !strings.Contains(r.Detail, "snapshot of the database") {
		t.Errorf("a table over the limit: %v", r)
	}
}

// The task of a going back is cancellable until the transaction has committed, and its note says so afterwards.
func TestTableRevertCancelAndCommittedNote(t *testing.T) {
	d := (&Ops{}).tableSnapshotRevertDefinition()
	if !d.Cancellable(task.Task{}) || d.Cancellable(task.Task{Mark: "reload-committed:0123456789ab"}) || d.Cancellable(task.Task{Mark: task.MarkUnreadable}) {
		t.Error("a going back is cancellable only before the commit")
	}
	if _, ok := trCommittedNote(task.Task{}); ok {
		t.Error("a going back that has not committed is not committed")
	}
	in := `{"database":"shop","schema":"public","table":"orders","before":9}`
	note, ok := trCommittedNote(task.Task{Mark: "reload-committed:0123456789ab", Input: []byte(in)})
	if !ok || !strings.Contains(note, "public.orders") || !strings.Contains(note, "snapshot 9") {
		t.Errorf("the note: %q", note)
	}
	if len(d.Steps) != 5 || d.Steps[2].Name != stepTRReload || d.Steps[2].Interruptible {
		t.Errorf("the steps of 15.4, and the reload is not interruptible: %+v", d.Steps)
	}
}

// The input is checked before a step acts on it: a name that is not a table, a class that is not known, a kept copy that has no id.
func TestTableRevertInputIsChecked(t *testing.T) {
	good := `{"database":"shop","schema":"public","table":"orders","tableClass":"ordinary","snapshot":7,"keepBefore":true,"before":9,"beforeNonce":"0123456789ab","reloadId":"fedcba987654","actor":"a"}`
	o := &Ops{}
	if _, err := o.trInputOfTask(task.Task{Input: []byte(good)}); err != nil {
		t.Fatalf("a good input: %v", err)
	}
	for name, in := range map[string]string{
		"a protected database":            strings.Replace(good, `"shop"`, `"postgres"`, 1),
		"no snapshot":                     strings.Replace(good, `"snapshot":7`, `"snapshot":0`, 1),
		"an unknown class":                strings.Replace(good, `"ordinary"`, `"other"`, 1),
		"a reload id that is not a nonce": strings.Replace(good, `"fedcba987654"`, `"x"`, 1),
		"a kept copy with no id":          strings.Replace(good, `"before":9`, `"before":0`, 1),
	} {
		if _, err := o.trInputOfTask(task.Task{Input: []byte(in)}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := o.trInputOfTask(task.Task{Input: []byte(strings.Replace(good, `"keepBefore":true,"before":9,"beforeNonce":"0123456789ab"`, `"keepBefore":false`, 1))}); err != nil {
		t.Errorf("a going back that keeps nothing needs no kept copy: %v", err)
	}
}

// A table that takes part in classic inheritance is refused (a parent's TRUNCATE empties its children, and a copy of it holds their rows).
func TestTableInheritanceIsRefused(t *testing.T) {
	f := tsFacts{Exists: true, Kind: "r", Persistence: "p", Class: tsClassOrdinary, Inherits: true}
	got := f.refusals("public", "p")
	if len(got) != 1 || got[0].Code != string(problem.TableNotSupported) || !strings.Contains(got[0].Detail, "inheritance") || f.planClass("public") != tsClassOther {
		t.Errorf("a table with inheritance: %v, class %s", got, f.planClass("public"))
	}
}

// The cause of a failure that the task shows is the server's message and SQLSTATE, never its detail; an error that is not the server's gets a word.
func TestSafeCause(t *testing.T) {
	got := reloadError(&pgconn.PgError{Code: "40P01", Message: "deadlock detected", Detail: "Process 5 waits for the row (7)"}, false, 600)
	var ce *closureError
	if !errors.As(got, &ce) || !strings.Contains(ce.msg, "deadlock detected") || !strings.Contains(ce.msg, "40P01") || strings.Contains(ce.msg, "(7)") || !ce.retry {
		t.Errorf("the cause: %v", got)
	}
	if c := safeCause(errors.New("dial tcp 10.0.0.5:5432: refused")); strings.Contains(c, "10.0.0.5") {
		t.Errorf("an address leaked: %s", c)
	}
	if !sameColumns([]trColumn{{Name: "a", Type: "int"}}, []trColumn{{Name: "a", Type: "int"}}) || sameColumns([]trColumn{{Name: "a"}}, []trColumn{{Name: "a"}, {Name: "b"}}) || sameColumns([]trColumn{{Name: "a", Type: "int"}}, []trColumn{{Name: "a", Type: "bigint"}}) {
		t.Error("sameColumns")
	}
}
