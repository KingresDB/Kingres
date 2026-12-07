// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

type recDriver struct {
	steps  []livetransfer.StepID
	inputs []livetransfer.TaskInput
	failAt livetransfer.StepID
}

func (d *recDriver) Do(_ context.Context, s livetransfer.StepID, in livetransfer.TaskInput) error {
	d.steps = append(d.steps, s)
	d.inputs = append(d.inputs, in)
	if s == d.failAt {
		return errors.New("boom")
	}
	return nil
}

func engineFor(t *testing.T, d livetransfer.Driver, rec livetransfer.RecoverFor) *task.Engine {
	t.Helper()
	now := func() time.Time { return time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC) }
	e, err := task.NewEngine(task.NewMemStoreClock(now), livetransfer.Definitions(d, rec), task.Options{Holder: "A", Now: now, Lease: 30 * time.Second, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func subjectOf(kind string) task.Subject {
	if kind == livetransfer.KindFailoverSlots {
		return task.Subject{Type: "cluster", ID: livetransfer.FailoverSlotsSubject}
	}
	return task.Subject{Type: livetransfer.SubjectType, ID: "12"}
}

func TestEveryKindRunsItsStepsInOrder(t *testing.T) {
	for _, kind := range livetransfer.TaskKinds {
		d := &recDriver{}
		e := engineFor(t, d, nil)
		tk, err := e.Submit(context.Background(), kind, subjectOf(kind), livetransfer.TaskInput{TransferID: 12, RemoveTargetTables: kind == livetransfer.KindAbandon}, "admin")
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		_ = e.RunNow(context.Background(), tk.ID, nil)
		got, _ := e.Get(context.Background(), tk.ID)
		if got.State != task.Done {
			t.Fatalf("%s: state %s, error %+v", kind, got.State, got.Error)
		}
		if !reflect.DeepEqual(d.steps, livetransfer.StepsOf(kind)) || len(d.steps) == 0 {
			t.Errorf("%s: steps %v, want %v", kind, d.steps, livetransfer.StepsOf(kind))
		}
		for _, in := range d.inputs {
			if in.TransferID != 12 || in.RemoveTargetTables != (kind == livetransfer.KindAbandon) {
				t.Errorf("%s: input %+v", kind, in)
			}
		}
	}
}

func TestAFailedStepFailsTheTaskAndStopsTheRest(t *testing.T) {
	d := &recDriver{failAt: livetransfer.StepPrepareSource}
	e := engineFor(t, d, nil)
	tk, _ := e.Submit(context.Background(), livetransfer.KindOutPrepare, subjectOf(livetransfer.KindOutPrepare), livetransfer.TaskInput{TransferID: 12}, "admin")
	_ = e.RunNow(context.Background(), tk.ID, nil)
	got, _ := e.Get(context.Background(), tk.ID)
	// The step that creates objects is NonIdempotent: its failure is recorded and nothing after it runs.
	if got.State != task.Failed && got.State != task.Paused {
		t.Fatalf("state %s", got.State)
	}
	want := []livetransfer.StepID{livetransfer.StepPrepareRecheck, livetransfer.StepPrepareRoles, livetransfer.StepPrepareRules, livetransfer.StepPrepareSource}
	if !reflect.DeepEqual(d.steps, want) {
		t.Errorf("steps %v, want %v", d.steps, want)
	}
}

func TestAnInputWithoutATransferIdIsRefused(t *testing.T) {
	d := &recDriver{}
	e := engineFor(t, d, nil)
	tk, err := e.Submit(context.Background(), livetransfer.KindOutFinish, subjectOf(livetransfer.KindOutFinish), livetransfer.TaskInput{}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	_ = e.RunNow(context.Background(), tk.ID, nil)
	got, _ := e.Get(context.Background(), tk.ID)
	if got.State != task.Failed || len(d.steps) != 0 {
		t.Errorf("state %s steps %v", got.State, d.steps)
	}
}

func TestWithoutADriverEveryStepSaysUnavailable(t *testing.T) {
	e := engineFor(t, nil, nil)
	tk, _ := e.Submit(context.Background(), livetransfer.KindPreflight, subjectOf(livetransfer.KindPreflight), livetransfer.TaskInput{TransferID: 3}, "admin")
	_ = e.RunNow(context.Background(), tk.ID, nil)
	got, _ := e.Get(context.Background(), tk.ID)
	if got.State != task.Failed || got.Error == nil {
		t.Fatalf("state %s", got.State)
	}
}

func TestTheStepsThatMakeObjectsAreNonIdempotent(t *testing.T) {
	// A step that is recorded as running when the leader dies must not run again unless its Recover says the work is not there: the slot and the
	// subscription are made before they are recorded as made.
	rec := func(context.Context, livetransfer.StepID, livetransfer.TaskInput) (bool, error) { return true, nil }
	for _, df := range livetransfer.Definitions(&recDriver{}, rec) {
		if df.Kind != livetransfer.KindOutPrepare {
			continue
		}
		for _, st := range df.Steps {
			switch st.Name {
			case "Create the publications and the slots", "Create the tables and the subscriptions on the target":
				if !st.NonIdempotent || st.Recover == nil {
					t.Errorf("%q must be NonIdempotent with a Recover", st.Name)
				}
			default:
				if st.NonIdempotent {
					t.Errorf("%q must be repeatable", st.Name)
				}
			}
		}
	}
	// Without a recover function no step has one: a crash fails the task with step_interrupted, which is the safe answer.
	for _, df := range livetransfer.Definitions(&recDriver{}, nil) {
		for _, st := range df.Steps {
			if st.Recover != nil {
				t.Errorf("%s: %q has a Recover without a function", df.Kind, st.Name)
			}
		}
	}
}

func TestCancelGuards(t *testing.T) {
	byKind := map[string]task.Definition{}
	for _, df := range livetransfer.Definitions(&recDriver{}, nil) {
		byKind[df.Kind] = df
	}
	at := func(done int) task.Task {
		tk := task.Task{Steps: make([]task.StepState, 6)}
		for i := 0; i < done; i++ {
			tk.Steps[i].State = task.StepDone
		}
		return tk
	}
	if byKind[livetransfer.KindPreflight].Cancellable != nil || byKind[livetransfer.KindOutCutover].Cancellable != nil {
		t.Error("a preflight and a cutover are always cancellable")
	}
	p := byKind[livetransfer.KindOutPrepare].Cancellable
	if !p(at(3)) || p(at(4)) {
		t.Error("a prepare is cancellable until its last step starts")
	}
	f := byKind[livetransfer.KindOutFinish].Cancellable
	if !f(at(0)) || !f(at(2)) || f(at(3)) {
		t.Error("a finish is cancellable only before it has removed the access rules")
	}
	for _, k := range []string{livetransfer.KindAbandon, livetransfer.KindFailoverSlots} {
		if byKind[k].Cancellable(at(0)) {
			t.Errorf("%s is never cancellable", k)
		}
	}
	if !byKind[livetransfer.KindOutFinish].Steps[3].Irreversible || !byKind[livetransfer.KindAbandon].Steps[1].Irreversible {
		t.Error("the removal of the slots is irreversible")
	}
}
