// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The stalled copy of the standby/preload race: the polling loop of the engine runs one task at a time, and a task that is claimed by the poll (it was interrupted
// when the lease of its holder was lost, for example by a restart of the instance that holds the system database) runs on the loop. The read back of a preload
// change waits for the copy of a standby that a standby.reconcile task makes, and that task can only be claimed by the same loop. A step that WAITS inside the
// loop keeps it for the whole wait and the task it waits for is never claimed (the copy stalled for as long as the wait, 30 minutes at most); a step that returns
// task.Later frees the loop, the other task runs, and the first one finishes.
func TestAStepThatWaitsFreesTheOnlyLoopForTheTaskItWaitsFor(t *testing.T) {
	for _, tc := range []struct {
		name  string
		later bool // the step returns task.Later (the fix) and not a blocking wait
		done  bool
	}{{"a blocking wait", false, false}, {"task.Later", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			made := make(chan struct{}) // the work of the second task
			defs := []task.Definition{
				{Kind: "test.waiter", Steps: []task.Step{{Name: "wait for the copy", Run: func(ctx context.Context, _ *task.Env) error {
					select {
					case <-made:
						return nil
					default:
					}
					if tc.later {
						return task.Later(time.Second, "waiting for the copy")
					}
					select {
					case <-made:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(4 * time.Second):
						return nil // the bound of the blocking wait, a long way after what the test looks at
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
				runEngineLoop(ctx, eng, func(context.Context) bool { return true }, nil, 5*time.Millisecond, slog.New(slog.DiscardHandler))
				close(finished)
			}()
			select {
			case <-made:
				if !tc.done {
					t.Error("the second task ran while the first one kept the only loop")
				}
			case <-time.After(1500 * time.Millisecond):
				if tc.done {
					t.Error("the task that the first one waits for was never claimed")
				}
			}
			if tc.done {
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					if got, _ := eng.Get(ctx, waiter.ID); got.State == task.Done {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if got, _ := eng.Get(ctx, waiter.ID); got.State != task.Done {
					t.Errorf("the waiting task is %s", got.State)
				}
			}
			cancel()
			<-finished
		})
	}
}

// flakyStore fails its first claims the way a restarted system database does (SQLSTATE 57P01), and then works.
type flakyStore struct {
	*task.MemStore
	failures int
}

func (f *flakyStore) Claim(ctx context.Context, holder string, lease time.Duration) (*task.Task, error) {
	if f.failures > 0 {
		f.failures--
		return nil, &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
	}
	return f.MemStore.Claim(ctx, holder, lease)
}

// A regression guard (the loop already behaved so before it was extracted into runEngineLoop; it is not a test of the fix of the stalled copy): an error of the store never ends the polling loop: the claims that fail while the system database restarts are logged, and the loop claims the task when the
// store answers again.
func TestTheEngineLoopSurvivesTheErrorsOfARestartingStore(t *testing.T) {
	ran := make(chan struct{})
	defs := []task.Definition{{Kind: "test.once", Steps: []task.Step{{Name: "run", Run: func(context.Context, *task.Env) error { close(ran); return nil }}}}}
	st := &flakyStore{MemStore: task.NewMemStore(), failures: 5}
	eng, err := task.NewEngine(st, defs, task.Options{Holder: "A", Poll: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := eng.Submit(ctx, "test.once", task.Subject{Type: "x", ID: "1"}, nil, "test"); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	go func() {
		runEngineLoop(ctx, eng, func(context.Context) bool { return true }, nil, 5*time.Millisecond, slog.New(slog.DiscardHandler))
		close(finished)
	}()
	select {
	case <-ran:
	case <-time.After(3 * time.Second):
		t.Error("the task was not claimed after the store recovered")
	}
	cancel()
	<-finished
	if st.failures != 0 {
		t.Errorf("%d of the failing claims were not made", st.failures)
	}
}
