// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// syncFake is the primary of one group as its server answers the internal call: the list names the standby until it is released, and it is back after
// comeBackAfter reads that follow the restore.
type syncFake struct {
	mu            sync.Mutex
	actions       []string
	listed        bool
	released      bool
	streaming     bool
	flush         int64
	flushStep     int64
	retained      int64
	limit         int64
	comeBackAfter int // reads after the restore before the standby is listed again (-1: never)
	reads         int
	restored      bool
	// atRelease and atRestore are called with the lock held, to check what the instance was doing.
	atRelease func()
	atRestore func()
}

func newSyncFake() *syncFake {
	return &syncFake{listed: true, streaming: true, limit: 4 << 30}
}

func (f *syncFake) MoveSync(_ context.Context, _ string, req wire.WalSyncRequest) (wire.WalSyncAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actions = append(f.actions, string(req.Action))
	switch req.Action {
	case wire.WalSyncRelease:
		if f.atRelease != nil {
			f.atRelease()
		}
		f.released, f.listed = true, false
	case wire.WalSyncRestore:
		if f.atRestore != nil {
			f.atRestore()
		}
		f.released, f.restored, f.reads = false, true, 0
	case wire.WalSyncState:
		f.flush += f.flushStep
		if f.restored {
			f.reads++
			if f.comeBackAfter >= 0 && f.reads > f.comeBackAfter {
				f.listed = true
			}
		}
	}
	return wire.WalSyncAnswer{Found: true, StandbyID: 9, Listed: f.listed, Streaming: f.streaming, Released: f.released, RetainedBytes: f.retained, FlushBytes: f.flush, SlotLimitBytes: f.limit}, nil
}

func (f *syncFake) count(action string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, a := range f.actions {
		if a == action {
			n++
		}
	}
	return n
}

// One standby of group 3 whose primary runs on server s2.
func standbyRig(t *testing.T) (*walRig, *syncFake) {
	t.Helper()
	list := []PreloadInstance{{ID: 101, Port: 5501, Role: "standby", Group: 3}}
	topo := []extregistry.Instance{{Server: "s2", ID: 7, Port: 5600, Role: "primary", Group: 3, HasStandby: true}}
	r := newWalRig(t, list, topo)
	f := newSyncFake()
	f.comeBackAfter = 1
	r.o.WalSync = f
	r.o.walSyncWaitFor, r.o.walBackWaitFor, r.o.walRateWindowFor = time.Second, 300*time.Millisecond, 20*time.Millisecond
	return r, f
}

// T-W5: the standby leaves the synchronous set before the instance is stopped (before the run call), the move waits until the primary no longer names it,
// and after the move the standby is given back and waited for.
func TestAStandbyLeavesTheSynchronousSetBeforeItsStopAndIsWaitedForAfterIt(t *testing.T) {
	r, f := standbyRig(t)
	f.atRelease = func() {
		if r.fake.runs[101] != 0 {
			t.Error("the standby was released after its stop was requested")
		}
	}
	f.atRestore = func() {
		if r.fake.runs[101] != 1 {
			t.Error("the standby was given back before the move ran")
		}
	}
	tk, err := r.o.MoveWalDirectory(context.Background(), "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	r.wait(tk.ID, task.Done)
	if f.count("release") != 1 || f.count("restore") != 1 {
		t.Fatalf("actions: %v", f.actions)
	}
	if !f.listed {
		t.Fatal("the task ended with the standby out of the list")
	}
}

// A standby that is not back in the list within the wait is a warning, not a rollback: the task pauses with startedWithWarning and the standby is
// under the rule of the agent again.
func TestAStandbyThatDoesNotComeBackPausesTheTaskWithAWarning(t *testing.T) {
	r, f := standbyRig(t)
	f.comeBackAfter = -1
	tk, err := r.o.MoveWalDirectory(context.Background(), "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	got := r.wait(tk.ID, task.Paused)
	if !strings.HasPrefix(got.Detail, walPauseWarning) {
		t.Fatalf("detail %q", got.Detail)
	}
	if f.count("restore") != 1 || f.released {
		t.Fatalf("the release was not ended: %v", f.actions)
	}
}

// A standby that was not in the list is neither released nor waited for.
func TestAStandbyThatWasNotInTheListIsNotReleasedAndNotWaitedFor(t *testing.T) {
	r, f := standbyRig(t)
	f.listed = false
	f.comeBackAfter = -1
	tk, err := r.o.MoveWalDirectory(context.Background(), "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	r.wait(tk.ID, task.Done)
	if f.count("release") != 0 {
		t.Fatalf("actions: %v", f.actions)
	}
}

// M29, the plan: the log that the slot could hold during the move, above half of the limit, refuses the move before any stop.
func TestTheSlotRuleRefusesAMoveBeforeAnyStop(t *testing.T) {
	r, f := standbyRig(t)
	f.flushStep = 1 << 30 // the primary writes a gigabyte between two readings
	tk, err := r.o.MoveWalDirectory(context.Background(), "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	got := r.wait(tk.ID, task.Failed)
	if got.Error == nil || got.Error.Code != CodeWalMoveSlotRisk {
		t.Fatalf("error: %+v", got.Error)
	}
	if r.fake.runs[101] != 0 || f.count("release") != 0 {
		t.Fatalf("something was stopped or released before the refusal: runs %v, actions %v", r.fake.runs, f.actions)
	}
	if !strings.Contains(got.Error.Message, "half of") {
		t.Fatalf("the message names no limit: %q", got.Error.Message)
	}
}

// A slot that already holds more than the limit allows is refused too, with a primary that writes nothing.
func TestTheSlotRuleCountsWhatTheSlotHoldsNow(t *testing.T) {
	r, f := standbyRig(t)
	f.retained = 3 << 30 // above half of 4 GiB
	tk, err := r.o.MoveWalDirectory(context.Background(), "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	got := r.wait(tk.ID, task.Failed)
	if got.Error == nil || got.Error.Code != CodeWalMoveSlotRisk {
		t.Fatalf("error: %+v", got.Error)
	}
}

// M29, the watch: the slot passes three quarters of the limit while the instance is stopped and before the point of no return: the move is rolled back,
// the standby goes back under the rule of the agent and the task fails with the code of a rollback.
func TestASlotThatPassesThreeQuartersRollsTheMoveBack(t *testing.T) {
	r, f := standbyRig(t)
	r.fake.onRun = func(int) {
		f.mu.Lock()
		f.retained = 3<<30 + 1<<29 // 3.5 GiB of 4
		f.mu.Unlock()
	}
	tk, err := r.o.MoveWalDirectory(context.Background(), "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	got := r.wait(tk.ID, task.Failed)
	if got.Error == nil || got.Error.Code != CodeWalMoveRolledBack || !strings.Contains(got.Error.Message, "slot") {
		t.Fatalf("error: %+v", got.Error)
	}
	if r.fake.ended[101] != "rolledBackLocally" {
		t.Fatalf("the server was not asked to roll back: %v", r.fake.calls)
	}
	if f.count("restore") != 1 {
		t.Fatalf("the standby was not given back: %v", f.actions)
	}
}

// A slot of a standby that is past the point of no return is not rolled back for retention: the move goes on.
func TestASlotIsNotWatchedAfterThePointOfNoReturn(t *testing.T) {
	r, f := standbyRig(t)
	r.fake.onRun = func(id int) {
		f.mu.Lock()
		f.retained = 3<<30 + 1<<29
		f.mu.Unlock()
		r.fake.passed[id] = true
	}
	tk, err := r.o.MoveWalDirectory(context.Background(), "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	r.wait(tk.ID, task.Done)
}

// The term hook: a move paused because its server did not answer is resumed when the server answers, with no click; one paused for another reason is not.
func TestTheTermHookResumesAMoveThatPausedForAServerThatAnswersAgain(t *testing.T) {
	r := newWalRig(t, []PreloadInstance{{ID: 101, Port: 5501, Role: "standby", Group: 3}}, nil)
	ctx := context.Background()
	r.fake.onRun = func(int) { r.fake.unreach = true }
	tk, err := r.o.MoveWalDirectory(ctx, "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	got := r.wait(tk.ID, task.Paused)
	if !strings.HasPrefix(got.Detail, walPauseUnreachable) {
		t.Fatalf("detail %q", got.Detail)
	}
	// still down: the hook leaves it paused
	if err := r.o.ResumeWalMoves(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if g, _ := r.eng.Get(ctx, tk.ID); g.State != task.Paused {
		t.Fatalf("the hook resumed a move whose server does not answer: %s", g.State)
	}
	r.fake.mu.Lock()
	r.fake.unreach, r.fake.onRun = false, nil
	r.fake.mu.Unlock()
	if err := r.o.ResumeWalMoves(ctx); err != nil {
		t.Fatal(err)
	}
	r.wait(tk.ID, task.Done)
}

func TestTheTermHookLeavesAMovePausedForAnotherReasonToAnOperator(t *testing.T) {
	r := newWalRig(t, []PreloadInstance{{ID: 101, Port: 5501, Role: "standby", Group: 3}}, nil)
	ctx := context.Background()
	r.fake.onRun = func(id int) { r.fake.state[id] = "failed"; r.fake.passed[id] = true }
	tk, err := r.o.MoveWalDirectory(ctx, "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	got := r.wait(tk.ID, task.Paused)
	if !strings.HasPrefix(got.Detail, walPauseWarning) {
		t.Fatalf("detail %q", got.Detail)
	}
	if err := r.o.ResumeWalMoves(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if g, _ := r.eng.Get(ctx, tk.ID); g.State != task.Paused {
		t.Fatalf("the hook resumed a move that waits for an operator: %s", g.State)
	}
}

// A step that the poll loop of the engine claimed does the short thing: it pauses with claimedByLoop and does not touch the server.
func TestAStepClaimedByThePollLoopPausesItself(t *testing.T) {
	r := newWalRig(t, []PreloadInstance{{ID: 101, Port: 5501, Role: "standby", Group: 3}}, nil)
	ctx := context.Background()
	in, err := r.o.PrepareWalMove(ctx, "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	tk, err := r.eng.Submit(ctx, KindWalMove, task.Subject{Type: "walmove", ID: "s1"}, in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if ran, err := r.eng.RunOnce(ctx); !ran || err != nil {
		t.Fatalf("ran %v err %v", ran, err)
	}
	got, _ := r.eng.Get(ctx, tk.ID)
	if got.State != task.Paused || !strings.HasPrefix(got.Detail, walPauseClaimed) {
		t.Fatalf("state %s detail %q", got.State, got.Detail)
	}
	for _, c := range r.fake.calls {
		if strings.HasPrefix(c, "run:") || strings.HasPrefix(c, "prepare:") {
			t.Fatalf("the server was touched by a step the loop claimed: %v", r.fake.calls)
		}
	}
	_ = errors.Is
}

// resumeTask for a move (0.41.0): the operator resumes a move that paused with startedWithWarning (the term hook leaves it alone); the step is entered
// again, asks the server to run, and the move ends.
func TestResumeTaskContinuesAMovePausedWithAWarning(t *testing.T) {
	r := newWalRig(t, []PreloadInstance{{ID: 101, Port: 5501, Role: "standby", Group: 3}}, nil)
	ctx := context.Background()
	r.fake.onRun = func(id int) { r.fake.state[id] = "failed"; r.fake.passed[id] = true }
	tk, err := r.o.MoveWalDirectory(ctx, "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	got := r.wait(tk.ID, task.Paused)
	if !strings.HasPrefix(got.Detail, walPauseWarning) {
		t.Fatalf("detail %q", got.Detail)
	}
	r.fake.mu.Lock()
	r.fake.onRun = nil
	r.fake.passed[101] = false
	r.fake.mu.Unlock()
	if _, err := r.o.ResumeTask(ctx, tk.ID); err != nil {
		t.Fatalf("the resume of a move paused with a warning: %v", err)
	}
	r.wait(tk.ID, task.Done)
	if r.fake.runs[101] != 2 {
		t.Fatalf("the server was asked to run %d times, want 2 (the first run and the resume)", r.fake.runs[101])
	}
}

// A cause that still holds brings the same pause again, with nothing undone: here the server again reports the failed check.
func TestResumeTaskOfAMoveWhoseCauseHoldsPausesAgain(t *testing.T) {
	r := newWalRig(t, []PreloadInstance{{ID: 101, Port: 5501, Role: "standby", Group: 3}}, nil)
	ctx := context.Background()
	r.fake.onRun = func(id int) { r.fake.state[id] = "failed"; r.fake.passed[id] = true }
	tk, err := r.o.MoveWalDirectory(ctx, "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	r.wait(tk.ID, task.Paused)
	if _, err := r.o.ResumeTask(ctx, tk.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for r.fake.runs[101] < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	got := r.wait(tk.ID, task.Paused)
	if !strings.HasPrefix(got.Detail, walPauseWarning) || r.fake.runs[101] != 2 {
		t.Fatalf("detail %q after %d runs", got.Detail, r.fake.runs[101])
	}
}

// A move whose server does not answer is refused (503 with a retry hint, the task stays paused), and a task that is not paused is refused.
func TestResumeTaskRefusesAMoveWhoseServerDoesNotAnswerAndAMoveThatIsNotPaused(t *testing.T) {
	r := newWalRig(t, []PreloadInstance{{ID: 101, Port: 5501, Role: "standby", Group: 3}}, nil)
	ctx := context.Background()
	r.fake.onRun = func(int) { r.fake.unreach = true }
	tk, err := r.o.MoveWalDirectory(ctx, "admin", "s1", ackReq)
	if err != nil {
		t.Fatal(err)
	}
	r.wait(tk.ID, task.Paused)
	_, err = r.o.ResumeTask(ctx, tk.ID)
	var pe *problem.Problem
	if !errors.As(err, &pe) || pe.Code != problem.ServiceUnavailable {
		t.Fatalf("the resume of a move whose server does not answer: %v", err)
	}
	if g, _ := r.eng.Get(ctx, tk.ID); g.State != task.Paused {
		t.Fatalf("the refused resume changed the task: %s", g.State)
	}
	r.fake.mu.Lock()
	r.fake.unreach, r.fake.onRun = false, nil
	r.fake.mu.Unlock()
	if _, err := r.o.ResumeTask(ctx, tk.ID); err != nil {
		t.Fatalf("the resume once the server answers: %v", err)
	}
	r.wait(tk.ID, task.Done)
	_, err = r.o.ResumeTask(ctx, tk.ID)
	if !errors.As(err, &pe) || pe.Code != problem.OperationInProgress {
		t.Fatalf("the resume of a finished move: %v", err)
	}
}
