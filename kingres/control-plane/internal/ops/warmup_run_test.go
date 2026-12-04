// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// T-E1 (design section 9, point 2): a value in the context given to the run function of SubmitHeld and to RunNow reaches Step.Run, and a task claimed by
// RunOnce (the poll loop) has none. A long step uses it to know that the poll loop took its task.
func TestTheMarkerReachesTheStepOfAHeldTaskAndNotOfAPolledOne(t *testing.T) {
	var marked, plain atomic.Int64
	def := task.Definition{Kind: "marker.test", Steps: []task.Step{{Name: "look", Run: func(ctx context.Context, _ *task.Env) error {
		if isDetached(ctx) {
			marked.Add(1)
		} else {
			plain.Add(1)
		}
		return nil
	}}}}
	e, err := task.NewEngine(task.NewMemStore(), []task.Definition{def}, task.Options{Holder: "h", Poll: time.Millisecond, Lease: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	o := &Ops{Log: slog.New(slog.DiscardHandler)}
	o.SetEngine(e)
	ctx := context.Background()
	if _, err := o.StartTaskHeld(ctx, "marker.test", "warmup", "held", nil, "a"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return marked.Load() == 1 })
	// The poll loop: Submit, then RunOnce.
	if _, err := e.Submit(ctx, "marker.test", task.Subject{Type: "warmup", ID: "polled"}, nil, "a"); err != nil {
		t.Fatal(err)
	}
	if ran, err := e.RunOnce(ctx); err != nil || !ran {
		t.Fatalf("RunOnce: %v %v", ran, err)
	}
	if plain.Load() != 1 || marked.Load() != 1 {
		t.Errorf("marked %d plain %d", marked.Load(), plain.Load())
	}
	// A resume run by the phase carries it again.
	tk, err := e.Submit(ctx, "marker.test", task.Subject{Type: "warmup", ID: "now"}, nil, "a")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.RunNow(withDetached(ctx), tk.ID, nil); err != nil {
		t.Fatal(err)
	}
	if marked.Load() != 2 {
		t.Errorf("RunNow with the marker: %d", marked.Load())
	}
	if isDetached(ctx) {
		t.Error("the marker is on a context that never had it")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("the condition did not come true")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The steps of the task and its rules: every cancel is accepted, the warm step can be interrupted, and a run is a reading (no undo).
func TestTheDefinitionOfAWarmRun(t *testing.T) {
	d := (&Ops{}).warmRunDefinitions()
	if len(d) != 1 || d[0].Kind != "memory.run" || len(d[0].Steps) != 3 {
		t.Fatalf("definition %+v", d)
	}
	names := []string{"Plan the run", "Warm", "Record the run"}
	for i, s := range d[0].Steps {
		if s.Name != names[i] || s.Interruptible != (i == 1) || s.NonIdempotent || s.Irreversible {
			t.Errorf("step %d: %+v", i, s)
		}
	}
	if d[0].Cancellable == nil || !d[0].Cancellable(task.Task{State: task.Running}) || !d[0].Cancellable(task.Task{State: task.Paused}) {
		t.Error("a run must always be cancellable")
	}
	if d[0].Committed != nil {
		t.Error("a run never passes a point of no return")
	}
	// The kind is one that the contract has and the engine registers.
	found := false
	for _, x := range (&Ops{}).Definitions() {
		if x.Kind == KindWarmupRun {
			found = true
		}
	}
	if !found {
		t.Error("memory.run is not among the definitions")
	}
	_ = warmup.PauseClaimedByLoop
}
