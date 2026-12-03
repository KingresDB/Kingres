// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterupgrade

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The wait steps of the run do not hold the polling loop of the engine. A task that only the poll can claim (the failover of a group whose server the run waits for, orphaned when
// the kingresd that ran it was restarted) must be claimed while the run waits; a wait that sleeps inside the step would hold the one loop of the engine, and the run would wait
// for a server that comes back only when that task has run (found by the cluster test of a failover of group 0 at the leader's own install).
func TestTheWaitOfTheRunDoesNotHoldTheLoopOfTheEngine(t *testing.T) {
	f := newFake()
	notYet := Health{Reachable: true, InstancesRunning: true, VersionIsTarget: true, StandbysInSync: false, LeasesHeld: true, Detail: "the old primary of group 0 is not back"}
	f.health["10.0.0.1"] = []Health{ready(), notYet} // ready before the install, then not back
	in := Input{Version: "0.3.0", Servers: servers3(), SysdbVersion: 61}
	clk := newFClock()
	engClk := newFClock()
	st := task.NewMemStoreClock(engClk.Now)
	ran := false
	other := task.Definition{Kind: "orphan.failover", Steps: []task.Step{{Name: "Finish", Run: func(context.Context, *task.Env) error { ran = true; return nil }}}}
	def := Definition(Deps{Cluster: f, Clock: clk.Clock(), Timing: DefaultTiming()})
	eng, err := task.NewEngine(st, []task.Definition{def, other}, task.Options{Holder: "A", Lease: 30 * time.Second, Now: engClk.Now, StoreTries: 1, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	up, err := eng.Submit(ctx, Kind, task.Subject{Type: SubjectType, ID: SubjectID}, in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	// one run of the loop: it goes on to the wait for the first server and returns there, with the run unfinished
	if _, err := eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := eng.Get(ctx, up.ID)
	if got.State != task.Running && got.State != task.Pending || !strings.Contains(got.Detail, "waiting for server 10.0.0.1") {
		t.Fatalf("the run is %s %q: the wait did not end the step for one poll", got.State, got.Detail)
	}
	// the other task is submitted while the run waits, and the loop claims it before it comes back to the run
	if _, err := eng.Submit(ctx, "orphan.failover", task.Subject{Type: "server", ID: "10.0.0.2"}, struct{}{}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the task that only the poll can claim did not run while the run waited")
	}
}

// twoEngines is two engines (two servers) over one store, with one fake cluster and one clock of the run, as the managers of two servers are: the run is claimed by whichever
// engine polls when the shortened lease of the waiting step has run out.
type twoEngines struct {
	t      *testing.T
	f      *fake
	clk    *fclock
	engClk *fclock
	a, b   *task.Engine
	id     int64
}

func newTwoEngines(t *testing.T, f *fake) *twoEngines {
	t.Helper()
	clk, engClk := newFClock(), newFClock()
	st := task.NewMemStoreClock(engClk.Now)
	mk := func(holder string) *task.Engine {
		def := Definition(Deps{Cluster: f, Clock: clk.Clock(), Timing: DefaultTiming()}) // each engine has a definition of its own, as each server has
		e, err := task.NewEngine(st, []task.Definition{def}, task.Options{Holder: holder, Lease: 30 * time.Second, Now: engClk.Now, StoreTries: 1, Logger: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	w := &twoEngines{t: t, f: f, clk: clk, engClk: engClk, a: mk("A"), b: mk("B")}
	up, err := w.a.Submit(context.Background(), Kind, task.Subject{Type: SubjectType, ID: SubjectID}, Input{Version: "0.3.0", Servers: servers3(), SysdbVersion: 61}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	w.id = up.ID
	return w
}

// cycle lets one engine claim and run the task once, then moves the clock of the run by one poll and the clock of the engines by a minute (the shortened lease runs out).
func (w *twoEngines) cycle(e *task.Engine) task.Task {
	w.t.Helper()
	if _, err := e.RunOnce(context.Background()); err != nil {
		w.t.Fatal(err)
	}
	got, err := e.Get(context.Background(), w.id)
	if err != nil {
		w.t.Fatal(err)
	}
	_ = w.clk.Sleep(context.Background(), DefaultTiming().Poll)
	_ = w.engClk.Sleep(context.Background(), time.Minute)
	return got
}

func neverBack() *fake {
	f := newFake()
	f.health["10.0.0.1"] = []Health{ready(), {Reachable: true, InstancesRunning: true, VersionIsTarget: true, StandbysInSync: false, LeasesHeld: true, Detail: "the old primary of group 0 is not back"}}
	return f
}

// The timeout of a wait counts from its first read across all the cycles in which the step returns task.Later: 15 minutes of polls of 5 seconds, not more, not less.
func TestTheTimeoutOfAWaitCountsAcrossTheCyclesOfLater(t *testing.T) {
	f := neverBack()
	w := newTwoEngines(t, f)
	start := time.Time{}
	var got task.Task
	for i := 0; i < 400; i++ {
		got = w.cycle(w.a)
		if i == 0 {
			start = w.clk.Now().Add(-DefaultTiming().Poll)
		}
		if got.State == task.Paused {
			break
		}
	}
	if got.State != task.Paused {
		t.Fatalf("the run is %s %q: the wait never timed out", got.State, got.Detail)
	}
	if waited := w.clk.Now().Sub(start); waited < 15*time.Minute || waited > 16*time.Minute {
		t.Errorf("the wait timed out after %v, want 15 minutes from the first read", waited)
	}
}

// A wait that goes on on another server counts from the first read on the first one: the start is in the task, not in the memory of the process that read first. With a start kept
// in memory the second engine would give the server the whole timeout again and the pause would come 10 minutes late.
func TestTheTimeoutOfAWaitCountsAcrossAHopToAnotherEngine(t *testing.T) {
	f := neverBack()
	w := newTwoEngines(t, f)
	var start time.Time
	for i := 0; i < 120; i++ { // 10 minutes on the first engine
		got := w.cycle(w.a)
		if i == 0 {
			start = w.clk.Now().Add(-DefaultTiming().Poll)
		}
		if got.State == task.Paused {
			t.Fatalf("paused early, after %v", w.clk.Now().Sub(start))
		}
	}
	var got task.Task
	for i := 0; i < 400 && got.State != task.Paused; i++ { // the rest on the second one
		got = w.cycle(w.b)
	}
	if got.State != task.Paused {
		t.Fatalf("the run is %s %q: the wait never timed out on the second engine", got.State, got.Detail)
	}
	if waited := w.clk.Now().Sub(start); waited < 15*time.Minute || waited > 16*time.Minute {
		t.Errorf("the wait timed out %v after its first read, want 15 minutes (a hop must not restart the wait)", waited)
	}
}

// A resume after the pause gives the server a fresh, full timeout: the pause replaces the detail that carried the old stamp.
func TestAResumeAfterAPauseGivesAFreshTimeout(t *testing.T) {
	f := neverBack()
	w := newTwoEngines(t, f)
	var got task.Task
	for i := 0; i < 400 && got.State != task.Paused; i++ {
		got = w.cycle(w.a)
	}
	if got.State != task.Paused {
		t.Fatal("the first wait never timed out")
	}
	if err := w.a.Resume(context.Background(), w.id); err != nil {
		t.Fatal(err)
	}
	resumed := w.clk.Now()
	got = task.Task{}
	for i := 0; i < 400 && got.State != task.Paused; i++ {
		got = w.cycle(w.b) // and on the other engine
	}
	if got.State != task.Paused {
		t.Fatal("the second wait never timed out")
	}
	if waited := w.clk.Now().Sub(resumed); waited < 15*time.Minute {
		t.Errorf("the resumed run paused again after %v: a resume must give the whole timeout again", waited)
	}
}

// A stamp that the detail still carries from another wait (the previous step, or another server) is not the start of this wait.
func TestTheStampOfAnotherWaitIsNotThisWaits(t *testing.T) {
	clk := newFClock()
	r := &run{d: Deps{Clock: clk.Clock(), Timing: DefaultTiming()}}
	old := clk.Now().Add(-time.Hour)
	stamped := func(wk string) *task.Env {
		return &task.Env{Task: task.Task{Detail: "waiting for server 10.0.0.1: x [wait " + wk + " began " + old.UTC().Format(time.RFC3339) + "]"}}
	}
	if got := r.waitSince(stamped(waitKey("wait", "10.0.0.1")), waitKey("wait", "10.0.0.1")); !got.Equal(old) {
		t.Errorf("the stamp of this wait was not read: %v", got)
	}
	for _, other := range []string{waitKey("wait", "10.0.0.2"), waitKey("install", "10.0.0.1"), waitKey("final", "check")} {
		if got := r.waitSince(stamped(waitKey("wait", "10.0.0.1")), other); !got.Equal(clk.Now()) {
			t.Errorf("the stamp of another wait was taken for %s: %v", other, got)
		}
	}
	if got := r.waitSince(&task.Env{Task: task.Task{Detail: "the run was paused at the request of an administrator"}}, waitKey("wait", "10.0.0.1")); !got.Equal(clk.Now()) {
		t.Errorf("a detail without a stamp gave %v", got)
	}
}

// An install that was sent is waited out on every later cycle of the step, as the loop of the step did: the helper that does not answer while the package replaces it, and a
// helper that has no record of the key after its own restart, are "not yet", not a failure of the step and not a reason to install again. The install is sent once.
func TestAnInstallThatWasSentSurvivesAStatusThatCannotBeReadOnReEntry(t *testing.T) {
	f := newFake()
	f.installEnd["10.0.0.1"] = InstallRunning
	r := newRig(t, f, nil)
	f.flipAfter = map[string]int{RequestKey(r.task.ID, 0, "10.0.0.1"): 8}
	f.statusErrAfterInstall = 3
	got := r.run()
	if got.State != task.Done {
		t.Fatalf("%s %q %+v", got.State, got.Detail, got.Error)
	}
	if f.count("Install 10.0.0.1") != 1 {
		t.Errorf("the install was sent %d times: %v", f.count("Install 10.0.0.1"), f.calls())
	}
}

func TestAnInstallThatWasSentSurvivesAnUnknownKeyOnReEntry(t *testing.T) {
	f := newFake()
	f.installEnd["10.0.0.1"] = InstallRunning
	r := newRig(t, f, nil)
	f.flipAfter = map[string]int{RequestKey(r.task.ID, 0, "10.0.0.1"): 8}
	f.unknownAfterInstall = 3
	got := r.run()
	if got.State != task.Done {
		t.Fatalf("%s %q %+v", got.State, got.Detail, got.Error)
	}
	if f.count("Install 10.0.0.1") != 1 || f.count("MarkMixed") != 3 {
		t.Errorf("the start path ran again: %v", f.calls())
	}
}

// A stamp in the future (a clock that is ahead on another server) counts as now.
func TestAStampInTheFutureCountsAsNow(t *testing.T) {
	clk := newFClock()
	r := &run{d: Deps{Clock: clk.Clock(), Timing: DefaultTiming()}}
	future := clk.Now().Add(3 * time.Hour)
	env := &task.Env{Task: task.Task{Detail: "x [wait wait/10.0.0.1 began " + future.UTC().Format(time.RFC3339) + "]"}}
	if got := r.waitSince(env, waitKey("wait", "10.0.0.1")); !got.Equal(clk.Now()) {
		t.Errorf("a stamp three hours ahead gave %v, want now", got)
	}
	// and one that cannot be read begins now
	env = &task.Env{Task: task.Task{Detail: "x [wait wait/10.0.0.1 began tomorrow]"}}
	if got := r.waitSince(env, waitKey("wait", "10.0.0.1")); !got.Equal(clk.Now()) {
		t.Errorf("an unreadable stamp gave %v, want now", got)
	}
}
