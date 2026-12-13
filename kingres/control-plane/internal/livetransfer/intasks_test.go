// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type fakeInSteps struct {
	log    []string
	failAt string
	failed []StepID
}

func (f *fakeInSteps) rec(n string) error {
	f.log = append(f.log, n)
	if f.failAt == n {
		return errors.New("boom")
	}
	return nil
}
func (f *fakeInSteps) Recheck(context.Context, int64) error              { return f.rec("recheck") }
func (f *fakeInSteps) Private(context.Context, int64) error              { return f.rec("private") }
func (f *fakeInSteps) Structure(context.Context, int64) error            { return f.rec("structure") }
func (f *fakeInSteps) Distribute(context.Context, int64) error           { return f.rec("distribute") }
func (f *fakeInSteps) Source(context.Context, int64) error               { return f.rec("source") }
func (f *fakeInSteps) Progress(context.Context, int64) error             { return f.rec("progress") }
func (f *fakeInSteps) Copying(context.Context, int64) error              { return f.rec("copying") }
func (f *fakeInSteps) Indexes(context.Context, int64) error              { return f.rec("indexes") }
func (f *fakeInSteps) Streaming(context.Context, int64) error            { return f.rec("streaming") }
func (f *fakeInSteps) Teardown(context.Context, int64) error             { return f.rec("teardown") }
func (f *fakeInSteps) CutLevel(context.Context, int64, TaskInput) error  { return f.rec("cutlevel") }
func (f *fakeInSteps) CutKeys(context.Context, int64, TaskInput) error   { return f.rec("cutkeys") }
func (f *fakeInSteps) CutVerify(context.Context, int64, TaskInput) error { return f.rec("cutverify") }
func (f *fakeInSteps) FinSequences(context.Context, int64) error         { return f.rec("finseq") }
func (f *fakeInSteps) FinQuiet(context.Context, int64) error             { return f.rec("finquiet") }
func (f *fakeInSteps) FinLedger(context.Context, int64) error            { return f.rec("finledger") }
func (f *fakeInSteps) FinViews(context.Context, int64) error             { return f.rec("finviews") }
func (f *fakeInSteps) FinRename(context.Context, int64) error            { return f.rec("finrename") }
func (f *fakeInSteps) FinSource(context.Context, int64) error            { return f.rec("finsource") }
func (f *fakeInSteps) Rules(_ context.Context, _ int64, apply bool) error {
	if apply {
		return f.rec("rules")
	}
	return f.rec("unrules")
}
func (f *fakeInSteps) SourceExists(context.Context, int64) (bool, error) { return true, nil }
func (f *fakeInSteps) PrepareFailed(_ context.Context, _ int64, s StepID, _ error) {
	f.failed = append(f.failed, s)
}

func TestInTasksHaveTheirStepsInOrder(t *testing.T) {
	want := []StepID{StepInRecheck, StepInPrivate, StepInRules, StepInStructure, StepInDistribute, StepInSource, StepInProgress, StepInCopying}
	if got := StepsOf(KindInPrepare); !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	defs := Definitions(InDriver{}, nil)
	seen := map[string]bool{}
	for _, d := range defs {
		seen[d.Kind] = true
	}
	for _, k := range InTaskKinds {
		if !seen[k] {
			t.Errorf("no definition for %s", k)
		}
	}
}

func TestInDriverRunsThePrepareInOrderAndTellsAFailure(t *testing.T) {
	f := &fakeInSteps{failAt: "structure"}
	d := InDriver{Steps: f}
	var err error
	for _, s := range StepsOf(KindInPrepare) {
		if err = d.Do(context.Background(), s, TaskInput{TransferID: 7}); err != nil {
			break
		}
	}
	if err == nil || !reflect.DeepEqual(f.log, []string{"recheck", "private", "rules", "structure"}) {
		t.Fatalf("%v %v", f.log, err)
	}
	if !reflect.DeepEqual(f.failed, []StepID{StepInStructure}) {
		t.Errorf("the failure was not told: %v", f.failed)
	}
	f2 := &fakeInSteps{}
	d2 := InDriver{Steps: f2}
	for _, k := range []string{KindInCutover, KindInFinish} {
		for _, s := range StepsOf(k) {
			if err := d2.Do(context.Background(), s, TaskInput{TransferID: 7}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !reflect.DeepEqual(f2.log, []string{"cutlevel", "cutkeys", "cutverify", "finquiet", "finseq", "finledger", "finviews", "finrename", "finsource"}) {
		t.Errorf("%v", f2.log)
	}
	if ok, _ := d.Recover(context.Background(), StepInSource, TaskInput{TransferID: 7}); !ok {
		t.Error("the slot step asks the source")
	}
}

type tagDriver struct {
	tag string
	got *string
}

func (d tagDriver) Do(context.Context, StepID, TaskInput) error { *d.got = d.tag; return nil }

func TestRouterSendsTheAbandonByDirection(t *testing.T) {
	var got string
	r := Router{Out: tagDriver{"out", &got}, In: tagDriver{"in", &got},
		Direction: func(_ context.Context, id int64) (string, error) {
			if id == 1 {
				return "in", nil
			}
			return "out", nil
		}}
	for _, c := range []struct {
		step StepID
		id   int64
		want string
	}{{StepAbandonTeardown, 1, "in"}, {StepAbandonTeardown, 2, "out"}, {StepInSource, 2, "in"}, {StepPrepareSource, 1, "out"}} {
		if err := r.Do(context.Background(), c.step, TaskInput{TransferID: c.id}); err != nil || got != c.want {
			t.Errorf("%+v: %s %v", c, got, err)
		}
	}
}
