// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

func guarded(t *testing.T, o task.Options, d ...task.Definition) *task.Engine {
	t.Helper()
	e, _ := guardedClock(t, o, d...)
	return e
}

func guardedClock(t *testing.T, o task.Options, d ...task.Definition) (*task.Engine, *clock) {
	t.Helper()
	clk := newClock()
	o.Holder, o.Lease, o.Now, o.StoreTries = "h1", 30*time.Second, clk.Now, 1
	e, err := task.NewEngine(task.NewMemStoreClock(clk.Now), d, o)
	if err != nil {
		t.Fatal(err)
	}
	return e, clk
}

// A guard that refuses a kind refuses it at the submission: nothing is created, the error comes back as it is, and a kind that the guard lets through is created as ever. The
// answer for the person is 409 restore_in_progress when the refusal names a restore.
func TestTheSubmitGuardRefusesBeforeAnythingIsCreated(t *testing.T) {
	c := &counter{n: map[string]int{}}
	var seen []string
	e := guarded(t, task.Options{SubmitGuard: func(kind string, input json.RawMessage) error {
		seen = append(seen, kind+" "+string(input))
		if kind == "test.kind" {
			return &task.ExcludedError{Kind: kind, Other: "backup.restore.cluster"}
		}
		return nil
	}}, defn(c, "a"))
	_, err := e.Submit(context.Background(), "test.kind", task.Subject{Type: "database", ID: "shop"}, map[string]any{"groups": []int{1}}, "alice")
	var xe *task.ExcludedError
	if !errors.As(err, &xe) || xe.Other != "backup.restore.cluster" {
		t.Fatalf("%v", err)
	}
	if p := xe.Problem(); p.Code != problem.RestoreInProgress {
		t.Fatalf("a task refused by a restore answers %s", p.Code)
	}
	if len(seen) != 1 || seen[0] != `test.kind {"groups":[1]}` {
		t.Fatalf("the guard saw %v", seen)
	}
	if list, _ := e.List(context.Background(), 10); len(list) != 0 {
		t.Fatalf("a refused task was created: %+v", list)
	}
	// the held submission of a task with secrets goes through the same guard
	if _, _, err := e.SubmitHeld(context.Background(), "test.kind", task.Subject{Type: "database", ID: "shop"}, struct{}{}, "alice"); !errors.As(err, &xe) {
		t.Fatalf("%v", err)
	}
	if _, err := e.Submit(context.Background(), "test.other", task.Subject{Type: "database", ID: "shop"}, struct{}{}, "alice"); errors.Is(err, task.ErrSubjectBusy) || xe == nil {
		t.Fatalf("%v", err)
	}
}

// A backup task that gives way to another operation keeps its own answer; one that is refused by a restore is told so.
func TestARefusalNamesTheRestoreOnlyForATaskThatIsNotAPartOfTheBackupFeature(t *testing.T) {
	if p := (&task.ExcludedError{Kind: "backup.run", Other: "backup.restore.instance"}).Problem(); p.Code != problem.OperationInProgress {
		t.Errorf("a backup task refused by a restore: %s", p.Code)
	}
	if p := (&task.ExcludedError{Kind: "server.add", Other: "backup.restore.instance"}).Problem(); p.Code != problem.RestoreInProgress {
		t.Errorf("a server operation refused by a restore: %s", p.Code)
	}
	if p := (&task.ExcludedError{Kind: "server.add", Other: "rebalance"}).Problem(); p.Code != problem.RebalanceInProgress {
		t.Errorf("another refusal changed: %s", p.Code)
	}
}

// A task that the task gate closes is not run: not by the poll, not by RunNow, and a run that is under way stands down at the next step; it runs when the gate opens.
func TestTheTaskGateKeepsAClosedTaskFromRunningAndLetsTheOthersRun(t *testing.T) {
	c := &counter{n: map[string]int{}}
	var open atomic.Bool
	e, clk := guardedClock(t, task.Options{TaskGate: func(tk task.Task) bool { return open.Load() || tk.SubjectID == "free" }}, defn(c, "a", "b"))
	held, _ := e.Submit(context.Background(), "test.kind", task.Subject{Type: "database", ID: "held"}, struct{}{}, "alice")
	// started by its id (the request that carries the secrets) and found by the poll: neither runs it
	if err := e.RunNow(context.Background(), held.ID, nil); err != nil || c.get("a") != 0 {
		t.Fatalf("%v (ran %d)", err, c.get("a"))
	}
	if _, err := e.Submit(context.Background(), "test.kind", task.Subject{Type: "database", ID: "held-too"}, struct{}{}, "alice"); err != nil {
		t.Fatal(err)
	}
	if ran, err := e.RunOnce(context.Background()); ran || err != nil || c.get("a") != 0 {
		t.Fatalf("a task whose gate is closed ran: %v %v", ran, err)
	}
	free, _ := e.Submit(context.Background(), "test.kind", task.Subject{Type: "database", ID: "free"}, struct{}{}, "alice")
	if err := e.RunNow(context.Background(), free.ID, nil); err != nil || c.get("a") != 1 || c.get("b") != 1 {
		t.Fatalf("a task whose gate is open did not run: %v (%d %d)", err, c.get("a"), c.get("b"))
	}
	open.Store(true)
	clk.Add(time.Minute) // the claim that stood down lapses with its lease, as it does for a closed gate
	if err := e.RunNow(context.Background(), held.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.Get(context.Background(), held.ID); got.State != task.Done || c.get("a") != 2 {
		t.Fatalf("after the gate opened: %+v", got)
	}
}
