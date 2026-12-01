// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// A step that returns Later does not hold the polling loop: the run ends without a verdict, the step goes back to pending, the lease is shortened to the asked time
// and the next claim of the SAME loop takes another task; the first task is claimed again when its short lease has run out and runs the step again from its start.
func TestLaterReleasesTheLoopAndRunsTheStepAgain(t *testing.T) {
	runs := map[string]int{}
	waits := 2
	waiter := task.Definition{Kind: "test.waiter", Steps: []task.Step{
		{Name: "a", Run: func(context.Context, *task.Env) error { runs["a"]++; return nil }},
		{Name: "b", Run: func(context.Context, *task.Env) error {
			runs["b"]++
			if waits > 0 {
				waits--
				return task.Later(5*time.Second, "waiting for the copy")
			}
			return nil
		}},
		{Name: "c", Run: func(context.Context, *task.Env) error { runs["c"]++; return nil }},
	}}
	other := task.Definition{Kind: "test.other", Steps: []task.Step{{Name: "x", Run: func(context.Context, *task.Env) error { runs["x"]++; return nil }}}}
	clk := newClock()
	st := task.NewMemStoreClock(clk.Now)
	e := engine(t, st, "h1", clk, waiter, other)
	ctx := context.Background()
	first, err := e.Submit(ctx, "test.waiter", task.Subject{Type: "cluster", ID: "1"}, nil, "alice")
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.Submit(ctx, "test.other", task.Subject{Type: "cluster", ID: "2"}, nil, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if ran, err := e.RunOnce(ctx); !ran || err != nil {
		t.Fatalf("RunOnce = %v, %v", ran, err)
	}
	got, _ := e.Get(ctx, first.ID)
	if got.State != task.Running || got.Steps[0].State != task.StepDone || got.Steps[1].State != task.StepPending || got.Detail != "waiting for the copy" {
		t.Fatalf("after the first wait: %+v", got)
	}
	// The same loop takes the other task now: the waiting one is not claimable before its short lease has run out.
	if ran, err := e.RunOnce(ctx); !ran || err != nil {
		t.Fatalf("the second RunOnce = %v, %v", ran, err)
	}
	if o, _ := e.Get(ctx, second.ID); o.State != task.Done {
		t.Fatalf("the task that the first one waits for is %s: the loop was held", o.State)
	}
	if ran, _ := e.RunOnce(ctx); ran {
		t.Fatal("the waiting task was claimed before its lease ran out")
	}
	clk.Add(6 * time.Second)
	if ran, err := e.RunOnce(ctx); !ran || err != nil {
		t.Fatalf("the third RunOnce = %v, %v", ran, err)
	}
	if got, _ = e.Get(ctx, first.ID); got.State != task.Running {
		t.Fatalf("after the second wait: %s", got.State)
	}
	clk.Add(6 * time.Second)
	if ran, err := e.RunOnce(ctx); !ran || err != nil {
		t.Fatalf("the fourth RunOnce = %v, %v", ran, err)
	}
	got, _ = e.Get(ctx, first.ID)
	if got.State != task.Done || runs["a"] != 1 || runs["b"] != 3 || runs["c"] != 1 || runs["x"] != 1 {
		t.Fatalf("end: %s, runs %v", got.State, runs)
	}
}

// A cancel that is asked for while the step runs is honoured at once when the step returns Later (as at a step boundary), not at the next claim; the task ends
// as cancelled and the step is not run again.
func TestACancelDuringALaterEndsTheTaskAtOnce(t *testing.T) {
	runs := 0
	var e *task.Engine
	var id int64
	d := task.Definition{Kind: "test.waiter", Steps: []task.Step{{Name: "wait", Run: func(ctx context.Context, _ *task.Env) error {
		runs++
		if err := e.Cancel(ctx, id); err != nil {
			t.Errorf("cancel: %v", err)
		}
		return task.Later(time.Minute, "waiting")
	}}}}
	clk := newClock()
	st := task.NewMemStoreClock(clk.Now)
	e = engine(t, st, "h1", clk, d)
	ctx := context.Background()
	tk, err := e.Submit(ctx, "test.waiter", task.Subject{Type: "cluster", ID: "1"}, nil, "alice")
	if err != nil {
		t.Fatal(err)
	}
	id = tk.ID
	if ran, err := e.RunOnce(ctx); !ran || err != nil {
		t.Fatalf("RunOnce = %v, %v", ran, err)
	}
	got, _ := e.Get(ctx, id)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != task.CodeCanceled {
		t.Fatalf("after the cancel: %s %+v", got.State, got.Error)
	}
	clk.Add(2 * time.Minute)
	if ran, _ := e.RunOnce(ctx); ran || runs != 1 {
		t.Errorf("the step ran again after the cancel: ran=%v runs=%d", ran, runs)
	}
}
