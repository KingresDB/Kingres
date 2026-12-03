// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"context"
	"testing"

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
