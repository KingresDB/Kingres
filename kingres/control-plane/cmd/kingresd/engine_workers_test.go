// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The stalled copy of the standby/preload race: a task that was interrupted (the lease of its holder was lost when the instance that holds the system database
// restarted) is claimed again by the poll of the engine, and it runs on the goroutine that claimed it. The read back of a preload change waits for the copy of a
// standby; the copy is made by a standby.reconcile task that was interrupted the same way and is claimable only by the poll. With one polling loop the first task
// kept the loop for as long as it waited and the second was never claimed (the record stayed "creating" for as long as the wait, 30 minutes at most). With
// several loops the second task runs and the first one ends.
func TestAWaitingTaskDoesNotKeepTheTaskItWaitsForFromRunning(t *testing.T) {
	for _, tc := range []struct {
		workers int
		done    bool
	}{{1, false}, {2, true}, {engineWorkers, true}} {
		made := make(chan struct{}) // the work of the second task
		defs := []task.Definition{
			{Kind: "test.waiter", Steps: []task.Step{{Name: "wait for the copy", Run: func(ctx context.Context, _ *task.Env) error {
				select {
				case <-made:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(3 * time.Second):
					return nil // the bound of the wait: the old behaviour, a long way after what the test looks at
				}
			}}}},
			{Kind: "test.copier", Steps: []task.Step{{Name: "make the copy", Run: func(context.Context, *task.Env) error { close(made); return nil }}}},
		}
		eng, err := task.NewEngine(task.NewMemStore(), defs, task.Options{Holder: "A", Poll: 5 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		waiter, err := eng.Submit(ctx, "test.waiter", task.Subject{Type: "x", ID: "1"}, nil, "test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.Submit(ctx, "test.copier", task.Subject{Type: "x", ID: "2"}, nil, "test"); err != nil {
			t.Fatal(err)
		}
		finished := make(chan struct{})
		go func() {
			runEngineWorkers(ctx, tc.workers, eng, func(context.Context) bool { return true }, nil, 5*time.Millisecond, slog.New(slog.DiscardHandler))
			close(finished)
		}()
		select {
		case <-made:
			if !tc.done {
				t.Errorf("%d loop(s): the second task ran while the first one kept the only loop", tc.workers)
			}
		case <-time.After(time.Second):
			if tc.done {
				t.Errorf("%d loops: the task that the first one waits for was never claimed", tc.workers)
			}
		}
		if tc.done {
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if got, _ := eng.Get(ctx, waiter.ID); got.State == task.Done {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if got, _ := eng.Get(ctx, waiter.ID); got.State != task.Done {
				t.Errorf("%d loops: the waiting task is %s", tc.workers, got.State)
			}
		}
		cancel()
		<-finished
	}
}
