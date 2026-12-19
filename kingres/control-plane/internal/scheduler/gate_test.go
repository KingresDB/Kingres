// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package scheduler_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// gate is a gate the test flips: 0 off, 1 on, 2 unreadable.
type gate struct{ v atomic.Int32 }

func (g *gate) fn(context.Context) (bool, error) {
	switch g.v.Load() {
	case 1:
		return true, nil
	case 2:
		return false, errors.New("unreadable")
	}
	return false, nil
}

func addGated(t *testing.T, f *fixture, name string, g *gate, runs *atomic.Int64) {
	t.Helper()
	if err := f.s.Add(scheduler.Job{Name: name, Every: 5 * time.Millisecond, Gate: g.fn,
		Run: func(context.Context, scheduler.Term) error { runs.Add(1); return nil }}); err != nil {
		t.Fatal(err)
	}
}

// A job whose gate reads off at the term start has no loop at all: no goroutine, no timer, no pass (rule 1 of phase 20).
func TestADormantJobHasNoLoopAndRunsNoPass(t *testing.T) {
	f := newFixture(t, 0)
	var g gate
	var runs, other atomic.Int64
	addGated(t, f, "gated", &g, &runs)
	if err := f.s.Add(scheduler.Job{Name: "plain", Every: 5 * time.Millisecond, Run: func(context.Context, scheduler.Term) error { other.Add(1); return nil }}); err != nil {
		t.Fatal(err)
	}
	f.v.set("a")
	f.start()
	eventually(t, "the plain job runs", func() bool { return other.Load() > 3 })
	time.Sleep(100 * time.Millisecond)
	if runs.Load() != 0 {
		t.Errorf("a dormant job ran %d passes", runs.Load())
	}
	if got := f.s.Running(); !slices.Equal(got, []string{"plain"}) {
		t.Errorf("Running() = %v, want [plain]", got)
	}
	f.stop(t)
}

// Reconcile starts a dormant job when its gate turns on and stops it when it turns off.
func TestReconcileStartsAndStopsAGatedJob(t *testing.T) {
	f := newFixture(t, 0)
	var g gate
	var runs atomic.Int64
	addGated(t, f, "gated", &g, &runs)
	f.v.set("a")
	f.start()
	eventually(t, "the term starts", func() bool { _, ok := f.s.Term(); return ok })
	g.v.Store(1)
	f.s.Reconcile(context.Background())
	eventually(t, "the job runs", func() bool { return runs.Load() > 2 })
	if got := f.s.Running(); !slices.Equal(got, []string{"gated"}) {
		t.Errorf("Running() = %v", got)
	}
	g.v.Store(0)
	f.s.Reconcile(context.Background())
	if got := f.s.Running(); len(got) != 0 {
		t.Errorf("Running() after off = %v", got)
	}
	time.Sleep(40 * time.Millisecond) // a pass that was running may end
	n := runs.Load()
	time.Sleep(100 * time.Millisecond)
	if runs.Load() != n {
		t.Errorf("a stopped job went on: %d then %d passes", n, runs.Load())
	}
	f.stop(t)
}

// A gate that cannot be read stops nothing and starts a job that is not running (a failed read is not "off").
func TestAnUnreadableGateIsNotOff(t *testing.T) {
	f := newFixture(t, 0)
	var g gate
	var runs atomic.Int64
	g.v.Store(2)
	addGated(t, f, "gated", &g, &runs)
	f.v.set("a")
	f.start()
	eventually(t, "the job starts at the term start although the gate cannot be read", func() bool { return runs.Load() > 2 })
	g.v.Store(2)
	f.s.Reconcile(context.Background())
	if got := f.s.Running(); !slices.Equal(got, []string{"gated"}) {
		t.Errorf("an unreadable gate stopped the job: Running() = %v", got)
	}
	f.stop(t)
}

// A new leader (a new term) evaluates the gate again: a job that was running under the old term is dormant in the new
// one when the gate reads off.
func TestANewTermReadsTheGateAgain(t *testing.T) {
	f := newFixture(t, 0)
	var g gate
	g.v.Store(1)
	var runs atomic.Int64
	addGated(t, f, "gated", &g, &runs)
	f.v.set("a")
	f.start()
	eventually(t, "the job runs", func() bool { return runs.Load() > 2 })
	g.v.Store(0) // switched off, but this leader does not reconcile (it was cut off at that moment)
	f.v.set("b")
	eventually(t, "the term ends", func() bool { _, ok := f.s.Term(); return !ok })
	f.v.set("a")
	eventually(t, "the second term starts", func() bool { _, ok := f.s.Term(); return ok && f.bumps.Load() >= 2 })
	n := runs.Load()
	time.Sleep(100 * time.Millisecond)
	if got := f.s.Running(); len(got) != 0 {
		t.Errorf("the new term started a job whose gate reads off: %v", got)
	}
	if runs.Load() > n+1 {
		t.Errorf("passes in the second term: %d then %d", n, runs.Load())
	}
	f.stop(t)
}

// A gate that goes off and on again while a pass is still running does not start a second pass beside it: the new loop waits for the old one to end.
func TestAJobStartedAgainWaitsForItsRunningPass(t *testing.T) {
	f := newFixture(t, 0)
	var g gate
	var inPass, overlap, runs atomic.Int64
	release := make(chan struct{})
	if err := f.s.Add(scheduler.Job{Name: "slow", Every: 5 * time.Millisecond, Gate: g.fn,
		Run: func(context.Context, scheduler.Term) error {
			if inPass.Add(1) > 1 {
				overlap.Add(1)
			}
			runs.Add(1)
			defer inPass.Add(-1)
			<-release // a pass that does not look at its context for a while
			return nil
		}}); err != nil {
		t.Fatal(err)
	}
	f.v.set("a")
	f.start()
	eventually(t, "the term starts", func() bool { _, ok := f.s.Term(); return ok })
	g.v.Store(1)
	f.s.Reconcile(context.Background())
	eventually(t, "a pass is running", func() bool { return inPass.Load() == 1 })
	g.v.Store(0)
	f.s.Reconcile(context.Background())
	g.v.Store(1)
	f.s.Reconcile(context.Background())
	time.Sleep(80 * time.Millisecond)
	if overlap.Load() != 0 || runs.Load() != 1 {
		t.Errorf("a second pass began beside the first: overlap %d, passes %d", overlap.Load(), runs.Load())
	}
	close(release)
	eventually(t, "the job runs again after the old pass ended", func() bool { return runs.Load() > 1 })
	if overlap.Load() != 0 {
		t.Errorf("overlap %d", overlap.Load())
	}
	f.stop(t)
}

// Two flips of the gate during one long pass (off, on, off, on) leave a third loop that is still behind the first pass, not only behind the second loop, which was
// cancelled without ever running.
func TestAJobStartedTwiceWaitsForTheFirstPass(t *testing.T) {
	f := newFixture(t, 0)
	var g gate
	var inPass, overlap, runs atomic.Int64
	release := make(chan struct{})
	if err := f.s.Add(scheduler.Job{Name: "slow2", Every: 5 * time.Millisecond, Gate: g.fn,
		Run: func(context.Context, scheduler.Term) error {
			if inPass.Add(1) > 1 {
				overlap.Add(1)
			}
			runs.Add(1)
			defer inPass.Add(-1)
			<-release
			return nil
		}}); err != nil {
		t.Fatal(err)
	}
	f.v.set("a")
	f.start()
	eventually(t, "the term starts", func() bool { _, ok := f.s.Term(); return ok })
	g.v.Store(1)
	f.s.Reconcile(context.Background())
	eventually(t, "a pass is running", func() bool { return inPass.Load() == 1 })
	for _, v := range []int32{0, 1, 0, 1} {
		g.v.Store(v)
		f.s.Reconcile(context.Background())
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)
	if overlap.Load() != 0 || runs.Load() != 1 {
		t.Errorf("a second pass began beside the first: overlap %d, passes %d", overlap.Load(), runs.Load())
	}
	close(release)
	eventually(t, "the job runs again after the old pass ended", func() bool { return runs.Load() > 1 })
	if overlap.Load() != 0 {
		t.Errorf("overlap %d", overlap.Load())
	}
	f.stop(t)
}
