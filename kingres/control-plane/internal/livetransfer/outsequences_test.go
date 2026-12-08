// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
)

// seq is a sequence as a server reports it: called says whether it handed out last (is_called).
func seq(name string, called bool, last, inc int64) SequenceState {
	return SequenceState{Name: name, Found: true, Called: called, Last: last, Increment: inc, Min: 1, Max: math.MaxInt64}
}

func TestWantedSequenceValue(t *testing.T) {
	desc := func(last int64) SequenceState {
		return SequenceState{Name: "s", Found: true, Called: true, Last: last, Increment: -1, Min: math.MinInt64, Max: -1}
	}
	cases := []struct {
		name   string
		groups []SequenceState
		want   int64
		ok     bool
	}{
		{"the largest of the groups plus the margin", []SequenceState{seq("s", true, 40, 1), seq("s", true, 90, 1), seq("s", true, 7, 1)}, 90 + SequenceMargin, true},
		{"the margin is in increments", []SequenceState{seq("s", true, 100, 10)}, 100 + 10*SequenceMargin, true},
		{"a group that has not called counts as the value before its start", []SequenceState{seq("s", false, 1, 1), seq("s", true, 5, 1)}, 5 + SequenceMargin, true},
		// review F3: RESTART WITH and setval(..., false) leave is_called false with last_value as the NEXT value; it must not read as unused
		{"RESTART WITH 5000 (is_called false)", []SequenceState{seq("s", false, 5000, 1)}, 4999 + SequenceMargin, true},
		{"setval(max+1, false) on one group", []SequenceState{seq("s", true, 10, 1), seq("s", false, 9001, 1)}, 9000 + SequenceMargin, true},
		{"never used anywhere is set from its start", []SequenceState{seq("s", false, 1, 1)}, SequenceMargin, true},
		{"held at the maximum", []SequenceState{{Name: "s", Found: true, Called: true, Last: 99, Increment: 1, Min: 1, Max: 100}}, 100, true},
		{"descending: the lowest value is the furthest", []SequenceState{desc(-50), desc(-10)}, -50 - SequenceMargin, true},
		{"no overflow", []SequenceState{{Name: "s", Found: true, Called: true, Last: math.MaxInt64 - 5, Increment: 1, Min: 1, Max: math.MaxInt64}}, math.MaxInt64, true},
		// review F2: a sequence of a local table is on one group only
		{"on one group of two", []SequenceState{{Name: "s"}, seq("s", true, 7, 1)}, 7 + SequenceMargin, true},
		{"on no group", []SequenceState{{Name: "s"}, {Name: "s"}}, 0, false},
	}
	for _, c := range cases {
		v, ok, err := WantedSequenceValue(c.groups)
		if err != nil || ok != c.ok || (ok && v != c.want) {
			t.Errorf("%s: got %d %v %v, want %d %v", c.name, v, ok, err, c.want, c.ok)
		}
	}
	// a group that has it and cannot be read is an error, never "unused" (F3: a missing privilege)
	bad := seq("s", false, 0, 1)
	bad.Err = errors.New("permission denied")
	if _, _, err := WantedSequenceValue([]SequenceState{seq("s", true, 1, 1), bad}); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("an unreadable sequence: %v", err)
	}
	if _, _, err := WantedSequenceValue([]SequenceState{seq("s", true, 1, 1), seq("s", true, 1, 2)}); !errors.Is(err, ErrPlan) {
		t.Errorf("another increment: %v", err)
	}
}

func TestReadSequenceTellsUncalledFromUnreadable(t *testing.T) {
	rows := func(value [][]string, valueErr error) func(context.Context, string, ...any) ([][]string, error) {
		return func(_ context.Context, sql string, _ ...any) ([][]string, error) {
			if strings.Contains(sql, "pg_sequences") {
				return [][]string{{"1", "1", "9223372036854775807"}}, nil
			}
			return value, valueErr
		}
	}
	st, err := ReadSequence(context.Background(), "public.s", rows([][]string{{"5000", "false"}}, nil))
	if err != nil || st.Err != nil || !st.Found || st.Called || st.Last != 5000 || st.Handed() != 4999 {
		t.Fatalf("%+v %v", st, err)
	}
	st, _ = ReadSequence(context.Background(), "public.s", rows(nil, errors.New("permission denied")))
	if st.Err == nil || !st.Found {
		t.Errorf("a failing read must be an error of the sequence, not unused: %+v", st)
	}
	st, _ = ReadSequence(context.Background(), "public.s", func(context.Context, string, ...any) ([][]string, error) { return nil, nil })
	if st.Found || st.Err != nil {
		t.Errorf("a sequence that is not there: %+v", st)
	}
	if q, err := SequenceValueSQL("app.My Seq"); err != nil || q != `SELECT last_value::text, is_called::text FROM "app"."My Seq"` {
		t.Errorf("%q %v", q, err)
	}
}

func syncRun(t *testing.T) (*OutRun, *fakeSource, *fakeTarget, *[]string) {
	r, _, s, tg, log := newRun()
	s.seqs = map[int]map[string]SequenceState{
		0: {"public.a_seq": seq("", true, 120, 1), "app.b_seq": seq("", false, 1, 1)},
		1: {"public.a_seq": seq("", true, 300, 1), "app.b_seq": seq("", true, 8, 1)},
	}
	tg.tableSeqs = []string{"public.a_seq", "app.b_seq"}
	tg.seqs = map[string]SequenceState{"public.a_seq": seq("", false, 1, 1), "app.b_seq": seq("", false, 1, 1)}
	return r, s, tg, log
}

func setvals(log []string) []string {
	var out []string
	for _, l := range log {
		if strings.Contains(l, "setval") {
			out = append(out, l)
		}
	}
	return out
}

type valueTarget struct {
	*fakeTarget
	set map[string]int64
}

func (v *valueTarget) Exec(ctx context.Context, st Stmt) error {
	if strings.Contains(st.SQL, "setval") {
		name := strings.ReplaceAll(st.Args[0].(string), `"`, "")
		v.set[name] = st.Args[1].(int64)
	}
	return v.fakeTarget.Exec(ctx, st)
}

func TestSyncSequencesValues(t *testing.T) {
	r, _, tg, _ := syncRun(t)
	vt := &valueTarget{fakeTarget: tg, set: map[string]int64{}}
	r.Target = vt
	res, err := r.SyncSequences(context.Background())
	if err != nil || len(res.Results) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if vt.set["public.a_seq"] != 300+SequenceMargin || vt.set["app.b_seq"] != 8+SequenceMargin {
		t.Errorf("%v", vt.set)
	}
	st, _ := SetSequence("public.a_seq", 5)
	if !strings.Contains(st.SQL, "setval($1::regclass, $2, true)") || st.Args[0] != `"public"."a_seq"` {
		t.Errorf("%+v", st)
	}
}

func TestSyncSequencesNeverLowersAndIsIdempotent(t *testing.T) {
	r, _, tg, _ := syncRun(t)
	vt := &valueTarget{fakeTarget: tg, set: map[string]int64{}}
	r.Target = vt
	tg.seqs["public.a_seq"] = seq("", true, 5000, 1)
	tg.seqs["app.b_seq"] = seq("", true, 3, 1)
	res, err := r.SyncSequences(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, lowered := vt.set["public.a_seq"]; lowered {
		t.Error("a sequence that was ahead was set again")
	}
	if vt.set["app.b_seq"] != 8+SequenceMargin || res.Results[0].Outcome != SeqUnchanged || res.Results[1].Outcome != SeqSet {
		t.Errorf("%v %+v", vt.set, res)
	}
	tg.seqs["app.b_seq"] = seq("", true, 8+SequenceMargin, 1)
	vt.set = map[string]int64{}
	if _, err := r.SyncSequences(context.Background()); err != nil || len(vt.set) != 0 {
		t.Errorf("the second pass set %v (%v)", vt.set, err)
	}
}

// F2: one sequence on one group only, and one that fails, never keep the others from being set.
func TestOneSequenceNeverBlocksTheOthers(t *testing.T) {
	r, s, tg, _ := syncRun(t)
	vt := &valueTarget{fakeTarget: tg, set: map[string]int64{}}
	r.Target = vt
	// b_seq is only on group 1 (a local table)
	delete(s.seqs[0], "app.b_seq")
	tg.tableSeqs = append([]string{"public.c_seq"}, tg.tableSeqs...)
	bad := seq("", true, 1, 1)
	bad.Err = errors.New("permission denied")
	s.seqs[0]["public.c_seq"] = bad
	s.seqs[1]["public.c_seq"] = seq("", true, 4, 1)
	tg.seqs["public.c_seq"] = seq("", false, 1, 1)
	res, err := r.SyncSequences(context.Background())
	if err == nil || len(res.Failed()) != 1 || res.Failed()[0].Name != "public.c_seq" {
		t.Fatalf("%+v %v", res, err)
	}
	if vt.set["public.a_seq"] != 300+SequenceMargin || vt.set["app.b_seq"] != 8+SequenceMargin {
		t.Errorf("the others were not set: %v", vt.set)
	}
	if !strings.Contains(res.Summary(), "public.c_seq") {
		t.Errorf("%s", res.Summary())
	}
	// a sequence that the target does not have fails on its own
	delete(tg.seqs, "app.b_seq")
	vt.set = map[string]int64{}
	if res, err = r.SyncSequences(context.Background()); err == nil || len(res.Failed()) != 2 || vt.set["public.a_seq"] == 0 {
		t.Errorf("%+v %v %v", res, err, vt.set)
	}
}

func TestSyncSequencesWithAGroupThatDoesNotAnswerSetsNothing(t *testing.T) {
	r, s, tg, log := syncRun(t)
	vt := &valueTarget{fakeTarget: tg, set: map[string]int64{}}
	r.Target = vt
	s.seqErr = map[int]error{1: errors.New("down")}
	if _, err := r.SyncSequences(context.Background()); err == nil {
		t.Fatal("a group that does not answer")
	}
	if len(vt.set) != 0 || len(setvals(*log)) != 0 {
		t.Errorf("a value was set from half of the groups: %v", vt.set)
	}
}

func TestSyncSequencesWithNoSequenceDoesNothing(t *testing.T) {
	r, _, _, _, log := newRun()
	if res, err := r.SyncSequences(context.Background()); len(res.Results) != 0 || err != nil || len(*log) != 0 {
		t.Errorf("%+v %v %v", res, err, *log)
	}
}

func TestTheCutoverAndTheFinishSetTheSequences(t *testing.T) {
	cut := StepsOf(KindOutCutover)
	if cut[len(cut)-1] != StepCutSequences {
		t.Errorf("%v", cut)
	}
	if StepsOf(KindOutFinish)[0] != StepFinishSequences {
		t.Errorf("%v", StepsOf(KindOutFinish))
	}
}

func TestTheDriverSetsTheSequencesAtTheCutoverAndTheFinish(t *testing.T) {
	for _, step := range []StepID{StepCutSequences, StepFinishSequences} {
		r, _, tg, log := syncRun(t)
		vt := &valueTarget{fakeTarget: tg, set: map[string]int64{}}
		r.Target = vt
		d, _, _ := driverFor(r)
		if err := d.Do(context.Background(), step, TaskInput{TransferID: 7}); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if len(vt.set) != 2 || len(setvals(*log)) != 2 {
			t.Errorf("%s: %v", step, vt.set)
		}
	}
}

func TestASequenceOfTheTargetThatTheClusterDoesNotHaveIsNotSet(t *testing.T) {
	r, _, tg, _ := syncRun(t)
	vt := &valueTarget{fakeTarget: tg, set: map[string]int64{}}
	r.Target = vt
	tg.tableSeqs = append(tg.tableSeqs, "public.only_here_seq")
	tg.seqs["public.only_here_seq"] = seq("", false, 1, 1)
	res, err := r.SyncSequences(context.Background())
	if err != nil || len(vt.set) != 2 || res.Results[2].Outcome != SeqSkipped {
		t.Fatalf("%+v %v %v", res, err, vt.set)
	}
}

func TestTableSequencesSQLFindsOwnedAndDefaultSequences(t *testing.T) {
	for _, want := range []string{"d.deptype IN ('a', 'i')", "pg_catalog.pg_attrdef", "relkind = 'S'", "$1::text[]"} {
		if !strings.Contains(TableSequencesSQL, want) {
			t.Errorf("the query lacks %q", want)
		}
	}
}

// G8 of the fourth review: a sequence name that carries a dot or a quote is read as the target gives it (quote_ident), not cut at the first dot.
func TestSplitSequenceName(t *testing.T) {
	for in, want := range map[string][2]string{
		`public.s_seq`:      {"public", "s_seq"},
		`public."My.Seq"`:   {"public", "My.Seq"},
		`"a.b".s`:           {"a.b", "s"},
		`"a.b"."c.d"`:       {"a.b", "c.d"},
		`public."a""b"`:     {"public", `a"b`},
		`public."odd name"`: {"public", "odd name"},
		`s`:                 {"public", "s"},
		`"unterminated.x`:   {`"unterminated`, "x"},
		`public."x"junk`:    {"public", `"x"junk`},
		`public.has"quote`:  {"public", `has"quote`},
	} {
		if s, n := splitSequenceName(in); s != want[0] || n != want[1] {
			t.Errorf("%q: got (%q, %q), want %v", in, s, n, want)
		}
	}
}
