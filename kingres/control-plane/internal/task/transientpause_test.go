// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// A transient pause is recorded with the prefix that the watcher on the leader looks for, an ordinary pause is not, and the operator's resume works for both.
func TestATransientPauseIsMarkedInTheDetail(t *testing.T) {
	for _, c := range []struct {
		name      string
		transient bool
	}{{"transient", true}, {"ordinary", false}} {
		t.Run(c.name, func(t *testing.T) {
			clk := newClock()
			st := task.NewMemStoreClock(clk.Now)
			d := task.Definition{Kind: "test.transient", Steps: []task.Step{{Name: "s", Run: func(context.Context, *task.Env) error {
				return &task.PauseError{Reason: "node 6 cannot be reached", Transient: c.transient}
			}}}}
			e := engine(t, st, "A", clk, d)
			ctx := context.Background()
			tk, _ := e.Submit(ctx, "test.transient", task.Subject{Type: "x", ID: "1"}, nil, "u")
			if ran, err := e.RunOnce(ctx); !ran || err != nil {
				t.Fatalf("%v %v", ran, err)
			}
			got, _ := e.Get(ctx, tk.ID)
			if got.State != task.Paused || task.IsTransientPause(got.Detail) != c.transient {
				t.Fatalf("state %s detail %q: transient should be %v", got.State, got.Detail, c.transient)
			}
			if err := e.Resume(ctx, tk.ID); err != nil {
				t.Fatalf("the operator's resume: %v", err)
			}
		})
	}
}

// pausedFixture submits a task whose step pauses with the detail, runs it once and returns the engine and the task as paused.
func pausedFixture(t *testing.T, st task.Store, clk *clock) (*task.Engine, task.Task) {
	t.Helper()
	d := task.Definition{Kind: "test.transient", Steps: []task.Step{{Name: "s", Run: func(context.Context, *task.Env) error {
		return &task.PauseError{Reason: "node 6 cannot be reached", Transient: true}
	}}}}
	e := engine(t, st, "A", clk, d)
	ctx := context.Background()
	tk, err := e.Submit(ctx, "test.transient", task.Subject{Type: "x", ID: "1"}, nil, "u")
	if err != nil {
		t.Fatal(err)
	}
	if ran, err := e.RunOnce(ctx); !ran || err != nil {
		t.Fatalf("%v %v", ran, err)
	}
	got, _ := e.Get(ctx, tk.ID)
	return e, got
}

// The conditional resume and the conditional detail change act only on the pause that the caller saw: a changed detail, another time of pause, or a task that
// is not paused any more is ErrNotPaused and changes nothing.
func conditionalResumeChecks(t *testing.T, st task.Store, clk *clock) {
	e, p := pausedFixture(t, st, clk)
	ctx := context.Background()
	if err := e.ResumeIf(ctx, p.ID, p.UpdatedAt, "another detail"); !errors.Is(err, task.ErrNotPaused) {
		t.Fatalf("another detail: %v", err)
	}
	if err := e.ResumeIf(ctx, p.ID, p.UpdatedAt.Add(time.Second), p.Detail); !errors.Is(err, task.ErrNotPaused) {
		t.Fatalf("another time of pause: %v", err)
	}
	if err := e.SetPausedDetailIf(ctx, p.ID, p.UpdatedAt, "another detail", "x"); !errors.Is(err, task.ErrNotPaused) {
		t.Fatalf("detail of another pause: %v", err)
	}
	if got, _ := e.Get(ctx, p.ID); got.State != task.Paused || got.Detail != p.Detail {
		t.Fatalf("a refused call changed the task: %s %q", got.State, got.Detail)
	}
	if err := e.SetPausedDetailIf(ctx, p.ID, p.UpdatedAt, p.Detail, "new detail"); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.Get(ctx, p.ID); got.Detail != "new detail" || !got.UpdatedAt.Equal(p.UpdatedAt) {
		t.Fatalf("detail %q, the time of the pause must stay (%v then, %v now)", got.Detail, p.UpdatedAt, got.UpdatedAt)
	}
	if err := e.ResumeIf(ctx, p.ID, p.UpdatedAt, p.Detail); !errors.Is(err, task.ErrNotPaused) {
		t.Fatalf("the old detail after the rewrite: %v", err)
	}
	if err := e.ResumeIf(ctx, p.ID, p.UpdatedAt, "new detail"); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.Get(ctx, p.ID); got.State != task.Pending {
		t.Fatalf("state %s", got.State)
	}
	if err := e.ResumeIf(ctx, p.ID, p.UpdatedAt, "new detail"); !errors.Is(err, task.ErrNotPaused) {
		t.Fatalf("a task that is pending: %v", err)
	}
}

func TestConditionalResumeOnTheMemStore(t *testing.T) {
	clk := newClock()
	conditionalResumeChecks(t, task.NewMemStoreClock(clk.Now), clk)
}

func TestConditionalResumeOnThePGStore(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	conditionalResumeChecks(t, task.NewPGStore(conn), newClock())
}

// The file store, which wraps the memory store, gives the same answers.
func TestConditionalResumeOnTheFileStore(t *testing.T) {
	clk := newClock()
	st, err := task.OpenFileStore(t.TempDir()+"/tasks.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	conditionalResumeChecks(t, st, clk)
}
