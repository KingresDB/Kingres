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

func seq(name string, used bool, last, inc int64) SequenceState {
	return SequenceState{Name: name, Found: true, Used: used, Last: last, Increment: inc, Min: 1, Max: math.MaxInt64}
}

func TestWantedSequenceValue(t *testing.T) {
	cases := []struct {
		name   string
		groups []SequenceState
		want   int64
		ok     bool
	}{
		{"the largest of the groups plus the margin", []SequenceState{seq("s", true, 40, 1), seq("s", true, 90, 1), seq("s", true, 7, 1)}, 90 + SequenceMargin, true},
		{"the margin is in increments", []SequenceState{seq("s", true, 100, 10)}, 100 + 10*SequenceMargin, true},
		{"a group that never used it counts for nothing", []SequenceState{seq("s", false, 0, 1), seq("s", true, 5, 1)}, 5 + SequenceMargin, true},
		{"no group used it", []SequenceState{seq("s", false, 0, 1), seq("s", false, 0, 1)}, 0, false},
		{"held at the maximum", []SequenceState{{Name: "s", Found: true, Used: true, Last: 99, Increment: 1, Min: 1, Max: 100}}, 100, true},
		{"descending: the lowest value is the furthest", []SequenceState{{Name: "s", Found: true, Used: true, Last: -50, Increment: -1, Min: math.MinInt64, Max: -1}, {Name: "s", Found: true, Used: true, Last: -10, Increment: -1, Min: math.MinInt64, Max: -1}}, -50 - SequenceMargin, true},
		{"no overflow", []SequenceState{{Name: "s", Found: true, Used: true, Last: math.MaxInt64 - 5, Increment: 1, Min: 1, Max: math.MaxInt64}}, math.MaxInt64, true},
	}
	for _, c := range cases {
		v, ok, err := WantedSequenceValue(c.groups)
		if err != nil || ok != c.ok || (ok && v != c.want) {
			t.Errorf("%s: got %d %v %v, want %d %v", c.name, v, ok, err, c.want, c.ok)
		}
	}
	// a group without the sequence, or one that has another shape, is an error and never a guess
	if _, _, err := WantedSequenceValue([]SequenceState{seq("s", true, 1, 1), {Name: "s"}}); !errors.Is(err, ErrPlan) {
		t.Errorf("a missing sequence: %v", err)
	}
	if _, _, err := WantedSequenceValue([]SequenceState{seq("s", true, 1, 1), seq("s", true, 1, 2)}); !errors.Is(err, ErrPlan) {
		t.Errorf("another increment: %v", err)
	}
}

func syncRun(t *testing.T) (*OutRun, *fakeSource, *fakeTarget, *[]string) {
	r, _, s, tg, log := newRun()
	s.seqs = map[int]map[string]SequenceState{
		0: {"public.a_seq": seq("", true, 120, 1), "app.b_seq": seq("", false, 0, 1)},
		1: {"public.a_seq": seq("", true, 300, 1), "app.b_seq": seq("", true, 8, 1)},
	}
	tg.tableSeqs = []string{"public.a_seq", "app.b_seq"}
	tg.seqs = map[string]SequenceState{"public.a_seq": seq("", false, 0, 1), "app.b_seq": seq("", false, 0, 1)}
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

func TestSyncSequencesSetsTheLargestOfTheGroupsPlusTheMargin(t *testing.T) {
	r, _, tg, log := syncRun(t)
	n, err := r.SyncSequences(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	sv := setvals(*log)
	if len(sv) != 2 {
		t.Fatalf("%v", sv)
	}
	_ = tg
	// the arguments are in the statement text of the fake log only as SQL; the values are checked through the statement builder
	st, _ := SetSequence("public.a_seq", 300+SequenceMargin)
	if st.Args[1] != int64(300+SequenceMargin) || !strings.Contains(st.SQL, "setval($1::regclass, $2, true)") || st.Args[0] != `"public"."a_seq"` {
		t.Errorf("%+v", st)
	}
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
	if _, err := r.SyncSequences(context.Background()); err != nil {
		t.Fatal(err)
	}
	if vt.set["public.a_seq"] != 300+SequenceMargin || vt.set["app.b_seq"] != 8+SequenceMargin {
		t.Errorf("%v", vt.set)
	}
}

func TestSyncSequencesNeverLowersAndIsIdempotent(t *testing.T) {
	r, _, tg, _ := syncRun(t)
	vt := &valueTarget{fakeTarget: tg, set: map[string]int64{}}
	r.Target = vt
	// the target is ahead of one and behind the other
	tg.seqs["public.a_seq"] = seq("", true, 5000, 1)
	tg.seqs["app.b_seq"] = seq("", true, 3, 1)
	n, err := r.SyncSequences(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if _, lowered := vt.set["public.a_seq"]; lowered {
		t.Error("a sequence that was ahead was set again")
	}
	if vt.set["app.b_seq"] != 8+SequenceMargin {
		t.Errorf("%v", vt.set)
	}
	// a second pass with the target where the first left it sets nothing, and the margin is not added again
	tg.seqs["app.b_seq"] = seq("", true, 8+SequenceMargin, 1)
	if n, err := r.SyncSequences(context.Background()); err != nil || n != 0 {
		t.Errorf("the second pass set %d (%v)", n, err)
	}
}

func TestSyncSequencesSetsNothingFromAPartialReading(t *testing.T) {
	r, s, tg, log := syncRun(t)
	vt := &valueTarget{fakeTarget: tg, set: map[string]int64{}}
	r.Target = vt
	s.seqErr = map[int]error{1: errors.New("down")}
	if n, err := r.SyncSequences(context.Background()); err == nil || n != 0 {
		t.Fatalf("a group that does not answer: %d %v", n, err)
	}
	if len(vt.set) != 0 || len(setvals(*log)) != 0 {
		t.Errorf("a value was set from half of the groups: %v", vt.set)
	}
	// a sequence that the target does not have is an error
	s.seqErr = nil
	delete(tg.seqs, "app.b_seq")
	if _, err := r.SyncSequences(context.Background()); !errors.Is(err, ErrPlan) {
		t.Errorf("a sequence that is not on the target: %v", err)
	}
}

func TestSyncSequencesWithNoSequenceDoesNothing(t *testing.T) {
	r, _, _, _, log := newRun()
	if n, err := r.SyncSequences(context.Background()); n != 0 || err != nil || len(*log) != 0 {
		t.Errorf("%d %v %v", n, err, *log)
	}
}

func TestTheCutoverAndTheFinishSetTheSequences(t *testing.T) {
	for _, k := range []string{KindOutCutover, KindOutFinish} {
		found := false
		for _, s := range StepsOf(k) {
			if s == StepCutSequences || s == StepFinishSequences {
				found = true
			}
		}
		if !found {
			t.Errorf("%s has no step that sets the sequences", k)
		}
	}
	// the cutover sets them after the verification, the finish before the removal of anything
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
	tg.seqs["public.only_here_seq"] = seq("", false, 0, 1)
	if n, err := r.SyncSequences(context.Background()); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	if _, set := vt.set["public.only_here_seq"]; set {
		t.Error("a sequence that only the target has was set")
	}
}

func TestTableSequencesSQLFindsOwnedAndDefaultSequences(t *testing.T) {
	for _, want := range []string{"d.deptype IN ('a', 'i')", "pg_catalog.pg_attrdef", "relkind = 'S'", "$1::text[]"} {
		if !strings.Contains(TableSequencesSQL, want) {
			t.Errorf("the query lacks %q", want)
		}
	}
}
