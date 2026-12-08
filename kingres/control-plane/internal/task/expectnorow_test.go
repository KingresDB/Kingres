// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// A step that has made the store a database without the row of its task (the restore of a cluster, between the promotion of the map group and the writing of its own row)
// says so, and a renewal that finds no row does not end it; a step that did not say so is ended, as before.
func TestARenewalThatFindsNoRowDoesNotEndAStepThatExpectsNone(t *testing.T) {
	for _, expect := range []bool{true, false} {
		clk := newClock()
		st := task.NewMemStoreClock(clk.Now)
		tick := make(chan time.Time)
		started, release, sawCancel := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
		d := task.Definition{Kind: "test.kind", Steps: []task.Step{{Name: "work", Run: func(ctx context.Context, env *task.Env) error {
			env.ExpectNoRow(expect)
			started <- struct{}{}
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				sawCancel <- struct{}{}
				return ctx.Err()
			}
		}}}}
		a, err := task.NewEngine(st, []task.Definition{d}, task.Options{Holder: "A", Lease: 30 * time.Second, Now: clk.Now, StoreTries: 1, RenewEvery: tick})
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		if _, err := a.Submit(ctx, "test.kind", task.Subject{Type: "x", ID: "1"}, nil, "u"); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := a.RunOnce(ctx); done <- err }()
		<-started
		st.FailOn(func(op string) error {
			if op == "renew" {
				return task.ErrNotFound
			}
			return nil
		})
		tick <- clk.Now()
		if expect {
			tick <- clk.Now() // returns when the loop has finished the first renewal
		}
		stopped := false
		select {
		case <-sawCancel:
			stopped = true
		case <-time.After(300 * time.Millisecond):
		}
		if stopped == expect {
			t.Fatalf("expect=%v: the step was stopped: %v", expect, stopped)
		}
		close(release)
		<-done
	}
}
