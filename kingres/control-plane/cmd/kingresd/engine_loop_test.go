// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"sync"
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
	mu       sync.Mutex
	failures int
}

// ClaimKinds is what the normal loop calls (the HA kinds are split off).
func (f *flakyStore) ClaimKinds(ctx context.Context, holder string, lease time.Duration, kf task.KindFilter) (*task.Task, error) {
	if f.fail() {
		return nil, &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
	}
	return f.MemStore.ClaimKinds(ctx, holder, lease, kf)
}

func (f *flakyStore) Claim(ctx context.Context, holder string, lease time.Duration) (*task.Task, error) {
	if f.fail() {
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

// The loop of the HA tasks (the audit of the orphaned failover): a normal task that runs long keeps the loop of the normal tasks, and a failover task that is claimed
// by polling (an orphan: it is pending here, as a task whose holder died is claimed again) runs on its own loop at once. With one loop, the failover waited for the
// long task to end; the mutant in the second case does that (the HA kinds are not split off) and the test fails.
func TestAHATaskIsClaimedWhileANormalTaskKeepsTheOtherLoop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		split bool // the HA kinds are split off (the fix)
	}{{"two loops", true}, {"one loop (mutant)", false}} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			started := make(chan struct{})
			haRan := make(chan struct{})
			defs := []task.Definition{
				{Kind: "test.long", Steps: []task.Step{{Name: "hold the loop", Run: func(ctx context.Context, _ *task.Env) error {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
					}
					return nil
				}}}},
				{Kind: "test.ha", Steps: []task.Step{{Name: "fail over", Run: func(context.Context, *task.Env) error { close(haRan); return nil }}}},
			}
			eng, err := task.NewEngine(task.NewMemStore(), defs, task.Options{Holder: "A", Poll: 5 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			if _, err := eng.Submit(ctx, "test.long", task.Subject{Type: "x", ID: "1"}, nil, "test"); err != nil {
				t.Fatal(err)
			}
			finished := make(chan struct{})
			go func() {
				leader := func(context.Context) bool { return true }
				if tc.split {
					runEngineLoops(ctx, eng, []string{"test.ha"}, leader, nil, 5*time.Millisecond, slog.New(slog.DiscardHandler))
				} else {
					// the mutant: every kind on one loop
					runKindLoop(ctx, eng, task.KindFilter{}, "the task engine", leader, nil, 5*time.Millisecond, slog.New(slog.DiscardHandler))
				}
				close(finished)
			}()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("the long task was not claimed")
			}
			if _, err := eng.Submit(ctx, "test.ha", task.Subject{Type: "y", ID: "1"}, nil, "test"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-haRan:
				if !tc.split {
					t.Error("the HA task ran while the only loop was held")
				}
			case <-time.After(1500 * time.Millisecond):
				if tc.split {
					t.Error("the HA task was not claimed while the other loop was held by a long task")
				}
			}
			close(release)
			if !tc.split {
				select {
				case <-haRan:
				case <-time.After(3 * time.Second):
					t.Error("the HA task never ran")
				}
			}
			cancel()
			<-finished
		})
	}
}

// The normal loop never claims an HA kind and the HA loop claims nothing else (the filter of the claim, on the memory store).
func TestTheKindFilterOfTheLoops(t *testing.T) {
	ha := []string{"test.ha"}
	st := task.NewMemStore()
	mk := func(kind, id string) {
		if _, err := st.Create(context.Background(), task.Task{Kind: kind, State: task.Pending, SubjectType: "x", SubjectID: id, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	mk("test.ha", "1")
	mk("test.other", "2")
	got, err := st.ClaimKinds(context.Background(), "A", time.Minute, task.KindFilter{Kinds: ha, Exclude: true})
	if err != nil || got == nil || got.Kind != "test.other" {
		t.Fatalf("the normal loop claimed %+v (%v)", got, err)
	}
	if got, _ := st.ClaimKinds(context.Background(), "A", time.Minute, task.KindFilter{Kinds: ha, Exclude: true}); got != nil {
		t.Errorf("the normal loop claimed the HA task %+v", got)
	}
	got, err = st.ClaimKinds(context.Background(), "A", time.Minute, task.KindFilter{Kinds: ha})
	if err != nil || got == nil || got.Kind != "test.ha" {
		t.Fatalf("the HA loop claimed %+v (%v)", got, err)
	}
}

// plainStore has only the methods of task.Store: it cannot claim by kind.
type plainStore struct{ task.Store }

// A store that cannot claim by kind does not make the loops fail at every poll: the one loop of every kind runs, and the task is claimed.
func TestAStoreThatCannotClaimByKindFallsBackToOneLoop(t *testing.T) {
	ran := make(chan struct{})
	defs := []task.Definition{{Kind: "test.once", Steps: []task.Step{{Name: "run", Run: func(context.Context, *task.Env) error { close(ran); return nil }}}}}
	eng, err := task.NewEngine(plainStore{task.NewMemStore()}, defs, task.Options{Holder: "A", Poll: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if eng.CanClaimByKind() {
		t.Fatal("the plain store claims by kind")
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
		t.Error("the task was not claimed by the single loop")
	}
	cancel()
	<-finished
}

// fail says whether this claim is one of the first ones, which fail (the claims come from several goroutines of the loop).
func (f *flakyStore) fail() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failures > 0 {
		f.failures--
		return true
	}
	return false
}
