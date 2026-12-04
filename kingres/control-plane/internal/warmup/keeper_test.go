// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// keeperEnv is a scheduler that leads (Self is the leader) with the keeper job over the in-memory settings.
type keeperEnv struct {
	st     *memStore
	r      *warmup.Reader
	sched  *scheduler.Scheduler
	passes atomic.Int64
	probes atomic.Int64
	terms  atomic.Int64
	leader atomic.Value // string
	cancel context.CancelFunc
	done   chan struct{}
}

func newKeeperEnv(t *testing.T) *keeperEnv {
	t.Helper()
	e := &keeperEnv{st: &memStore{}, done: make(chan struct{})}
	e.r = &warmup.Reader{Store: e.st}
	e.leader.Store("a")
	s, err := scheduler.New(scheduler.Config{
		Self: "a", Poll: 10 * time.Millisecond,
		Leader: func(context.Context) (string, error) { return e.leader.Load().(string), nil },
		Bump:   func(context.Context) (scheduler.Term, error) { return scheduler.Term(e.terms.Add(1)), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	e.sched = s
	job := warmup.KeeperJob(e.r, 5*time.Millisecond, e.sched.Reconcile, func(context.Context, scheduler.Term, warmup.Settings) error {
		e.passes.Add(1)
		return nil
	}, func(context.Context, scheduler.Term, warmup.Settings) error {
		e.probes.Add(1)
		return nil
	})
	if err := s.Add(job); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *keeperEnv) start() {
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	go func() { e.sched.Run(ctx); close(e.done) }()
}

func (e *keeperEnv) stop(t *testing.T) {
	t.Helper()
	e.cancel()
	select {
	case <-e.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the scheduler did not stop")
	}
}

func (e *keeperEnv) set(t *testing.T, doc string) {
	t.Helper()
	e.st.mu.Lock()
	e.st.raw = []byte(doc)
	e.st.mu.Unlock()
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for: %s", what)
}

const keeperOn = `{"enabled": true, "keeper": {"enabled": true}}`

func (e *keeperEnv) running() []string { return e.sched.Running() }

// 3.20 (a): the feature and the keeper are on; the master switch is switched off through the leader, whose Reconcile stops the loop at once;
// a new leader then starts no loop (the gate reads off at its term start) and no pass runs.
func TestKeeperIsDormantWhileOffAndStopsAtOnce(t *testing.T) {
	e := newKeeperEnv(t)
	e.start()
	defer e.stop(t)
	eventually(t, "a term", func() bool { _, ok := e.sched.Term(); return ok })
	time.Sleep(60 * time.Millisecond)
	if len(e.running()) != 0 || e.passes.Load() != 0 {
		t.Fatalf("a keeper that was never switched on has a loop %v or ran %d passes", e.running(), e.passes.Load())
	}
	e.set(t, keeperOn)
	e.sched.Reconcile(context.Background())
	eventually(t, "the keeper runs", func() bool { return e.passes.Load() > 2 })
	if !slices.Equal(e.running(), []string{warmup.KeeperJobName}) {
		t.Errorf("Running() = %v", e.running())
	}
	e.set(t, `{"enabled": false, "keeper": {"enabled": true}}`)
	e.sched.Reconcile(context.Background())
	if len(e.running()) != 0 {
		t.Errorf("the loop is still there after the switch was turned off: %v", e.running())
	}
	time.Sleep(40 * time.Millisecond)
	n := e.passes.Load()
	// A change of the leader: the old term ends, the new one reads the gate before it starts any loop.
	e.leader.Store("b")
	eventually(t, "the term ends", func() bool { _, ok := e.sched.Term(); return !ok })
	e.leader.Store("a")
	eventually(t, "the next term", func() bool { _, ok := e.sched.Term(); return ok && e.terms.Load() >= 2 })
	time.Sleep(80 * time.Millisecond)
	if len(e.running()) != 0 || e.passes.Load() > n+1 {
		t.Errorf("the new leader started the keeper while the switch reads off: %v, passes %d then %d", e.running(), n, e.passes.Load())
	}
}

// 3.20 (b), a tick that meets "off" without a Reconcile of its leader (a write and a leader change at the same moment): it ends at once and
// calls Reconcile itself, which stops the loop; at most one empty tick runs.
func TestAStaleLoopStopsItselfAtItsNextTick(t *testing.T) {
	e := newKeeperEnv(t)
	e.set(t, keeperOn)
	e.start()
	defer e.stop(t)
	eventually(t, "the keeper runs at the term start", func() bool { return e.passes.Load() > 2 })
	e.set(t, `{"enabled": false}`) // no Reconcile from outside
	eventually(t, "the loop ends by itself", func() bool { return len(e.running()) == 0 })
	n := e.passes.Load()
	time.Sleep(80 * time.Millisecond)
	if e.passes.Load() > n {
		t.Errorf("passes after the tick met off: %d then %d", n, e.passes.Load())
	}
}

// 3.20 (c): switched on through a leader that dies before its Reconcile: the next leader starts the keeper at its term start.
func TestANewLeaderStartsTheKeeperWhenTheSettingSaysOn(t *testing.T) {
	e := newKeeperEnv(t)
	e.start()
	defer e.stop(t)
	eventually(t, "a term", func() bool { _, ok := e.sched.Term(); return ok })
	e.set(t, keeperOn) // the write happened, the Reconcile did not
	time.Sleep(40 * time.Millisecond)
	if len(e.running()) != 0 {
		t.Fatalf("a keeper started without a Reconcile: %v", e.running())
	}
	e.leader.Store("b")
	eventually(t, "the term ends", func() bool { _, ok := e.sched.Term(); return !ok })
	e.leader.Store("a")
	eventually(t, "the keeper runs under the new term", func() bool { return e.passes.Load() > 2 })
}

// 3.20 (f): a failed read is not "off": a term start with an unreadable setting starts the loop, whose ticks do nothing, and the loop stays;
// when the read succeeds again the passes go on.
func TestAFailedReadNeitherStartsPassesNorStopsTheLoop(t *testing.T) {
	e := newKeeperEnv(t)
	e.set(t, keeperOn)
	e.st.fail = errors.New("the system database is down")
	e.start()
	defer e.stop(t)
	eventually(t, "the loop is started although the gate cannot be read", func() bool { return slices.Equal(e.running(), []string{warmup.KeeperJobName}) })
	time.Sleep(60 * time.Millisecond)
	if e.passes.Load() != 0 {
		t.Errorf("%d passes ran while the setting could not be read", e.passes.Load())
	}
	if !slices.Equal(e.running(), []string{warmup.KeeperJobName}) {
		t.Errorf("an unreadable setting stopped the loop: %v", e.running())
	}
	e.st.mu.Lock()
	e.st.fail = nil
	e.st.mu.Unlock()
	eventually(t, "the passes come back", func() bool { return e.passes.Load() > 2 })
}

// A pause of all warming (pauseAllWarming) holds the passes without stopping the loop.
func TestPauseHoldsThePassesNotTheLoop(t *testing.T) {
	e := newKeeperEnv(t)
	e.set(t, keeperOn)
	e.start()
	defer e.stop(t)
	eventually(t, "passes", func() bool { return e.passes.Load() > 2 })
	sv := &warmup.Service{Reader: e.r}
	if _, err := sv.PauseAll(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	n := e.passes.Load()
	time.Sleep(80 * time.Millisecond)
	if e.passes.Load() != n || len(e.running()) != 1 {
		t.Errorf("paused: passes %d then %d, running %v", n, e.passes.Load(), e.running())
	}
}

const prewarmOnly = `{"enabled": true, "keeper": {"enabled": false}, "autoPrewarm": {"enabled": true}}`

// Step 11: the job of the keeper also runs while only the part autoPrewarm is on, and then it runs the light probe, never a pass of the keeper;
// with both parts on it runs the passes (which probe themselves); with neither on it is dormant; the master switch is above both.
func TestTheJobRunsTheProbeAloneWhenOnlyTheAutoPrewarmIsOn(t *testing.T) {
	e := newKeeperEnv(t)
	e.start()
	defer e.stop(t)
	eventually(t, "a term", func() bool { _, ok := e.sched.Term(); return ok })
	e.set(t, prewarmOnly)
	e.sched.Reconcile(context.Background())
	eventually(t, "the probe runs", func() bool { return e.probes.Load() > 2 })
	if e.passes.Load() != 0 || !slices.Equal(e.running(), []string{warmup.KeeperJobName}) {
		t.Fatalf("passes %d, running %v: a keeper pass ran with the keeper part off", e.passes.Load(), e.running())
	}
	// Both on: the passes take over and the probe alone stops.
	e.set(t, `{"enabled": true, "keeper": {"enabled": true}, "autoPrewarm": {"enabled": true}}`)
	e.sched.Reconcile(context.Background())
	eventually(t, "passes", func() bool { return e.passes.Load() > 2 })
	time.Sleep(30 * time.Millisecond)
	n := e.probes.Load()
	time.Sleep(60 * time.Millisecond)
	if e.probes.Load() > n+1 {
		t.Errorf("the probe alone ran beside the passes: %d then %d", n, e.probes.Load())
	}
	// The master switch off: dormant at once.
	e.set(t, `{"enabled": false, "keeper": {"enabled": true}, "autoPrewarm": {"enabled": true}}`)
	e.sched.Reconcile(context.Background())
	if len(e.running()) != 0 {
		t.Errorf("the loop runs with the master switch off: %v", e.running())
	}
	// Neither part: dormant.
	e.set(t, `{"enabled": true, "keeper": {"enabled": false}, "autoPrewarm": {"enabled": false}}`)
	e.sched.Reconcile(context.Background())
	if len(e.running()) != 0 {
		t.Errorf("the loop runs with both parts off: %v", e.running())
	}
}
