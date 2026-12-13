// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package supervise

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// rig is a server with primary instances whose state the test sets.
type rig struct {
	mu      sync.Mutex
	now     time.Time
	crashed map[int]bool
	running map[int]bool
	starts  map[int]int
	failing map[int]error
	groups  map[int]int32
	allowed map[int32]bool
	notes   []string
}

func newRig() *rig {
	return &rig{now: time.Unix(1_700_000_000, 0), crashed: map[int]bool{}, running: map[int]bool{1: true}, starts: map[int]int{},
		failing: map[int]error{}, groups: map[int]int32{1: 1}, allowed: map[int32]bool{1: true}}
}

var errHeld = errors.New("held back by a marker")

func (r *rig) supervisor() *Supervisor {
	s := &Supervisor{Now: func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }}
	s.P = Ports{
		Primaries: func() []Primary {
			r.mu.Lock()
			defer r.mu.Unlock()
			var out []Primary
			for id, g := range r.groups {
				out = append(out, Primary{ID: id, Group: g})
			}
			return out
		},
		Crashed: func(_ context.Context, id int) (bool, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.crashed[id], nil
		},
		Running: func(_ context.Context, id int) (bool, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.running[id], nil
		},
		Start: func(_ context.Context, id int) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			if err := r.failing[id]; err != nil {
				return err
			}
			r.starts[id]++
			r.crashed[id], r.running[id] = false, true
			return nil
		},
		Allowed: func(g int32) bool { r.mu.Lock(); defer r.mu.Unlock(); return r.allowed[g] },
		Refused: func(err error) bool { return errors.Is(err, errHeld) },
		Note: func(p Primary, _ time.Duration, started bool, err error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if started {
				r.notes = append(r.notes, "started")
			} else {
				r.notes = append(r.notes, "failed: "+err.Error())
			}
		},
	}
	return s
}

func (r *rig) advance(d time.Duration) { r.mu.Lock(); r.now = r.now.Add(d); r.mu.Unlock() }

func (r *rig) crash(id int) { r.mu.Lock(); r.crashed[id], r.running[id] = true, false; r.mu.Unlock() }

func (r *rig) startsOf(id int) int { r.mu.Lock(); defer r.mu.Unlock(); return r.starts[id] }

// A primary that runs is left alone; one whose postmaster crashed is started at the next look, once.
func TestACrashedPrimaryIsStartedOnceAndARunningOneIsLeftAlone(t *testing.T) {
	r := newRig()
	s := r.supervisor()
	ctx := context.Background()
	if got := s.Step(ctx); len(got) != 0 || r.startsOf(1) != 0 {
		t.Fatalf("a running primary was touched: %v", got)
	}
	r.crash(1)
	if got := s.Step(ctx); len(got) != 1 || r.startsOf(1) != 1 {
		t.Fatalf("the crashed primary was not started: %v starts=%d", got, r.startsOf(1))
	}
	if got := s.Step(ctx); len(got) != 0 || r.startsOf(1) != 1 {
		t.Fatalf("a started primary was started again: %v starts=%d", got, r.startsOf(1))
	}
	if d := s.Down(); len(d) != 0 {
		t.Fatalf("nothing is down now: %v", d)
	}
}

// An instance that is only stopped (no crash evidence) is never started: an operator, a fence and a failover stop instances on purpose.
func TestAStoppedPrimaryIsNotStarted(t *testing.T) {
	r := newRig()
	r.running[1] = false // down, but Crashed says no: its lock file is gone
	s := r.supervisor()
	for i := 0; i < 5; i++ {
		s.Step(context.Background())
		r.advance(10 * time.Second)
	}
	if r.startsOf(1) != 0 {
		t.Fatalf("a stopped primary was started %d times", r.startsOf(1))
	}
}

// A start that fails is repeated after a pause that doubles up to the bound; the crash is listed as down until the instance runs; the failure is noted.
func TestAFailedStartIsRepeatedWithAGrowingPauseUntilItWorks(t *testing.T) {
	r := newRig()
	s := r.supervisor()
	s.MaxPause = 20 * time.Second
	ctx := context.Background()
	r.crash(1)
	r.failing[1] = errors.New("pg_ctl: could not start")
	attempts := 0
	pauses := []time.Duration{}
	last := r.now
	for i := 0; i < 400 && attempts < 6; i++ {
		before := len(r.notes)
		s.Step(ctx)
		if len(r.notes) > before {
			attempts++
			pauses = append(pauses, r.now.Sub(last))
			last = r.now
		}
		r.advance(time.Second)
	}
	if attempts != 6 {
		t.Fatalf("attempts=%d pauses=%v", attempts, pauses)
	}
	want := []time.Duration{0, 5 * time.Second, 10 * time.Second, 20 * time.Second, 20 * time.Second, 20 * time.Second}
	for i, w := range want {
		if i > 0 && (pauses[i] < w || pauses[i] > w+2*time.Second) {
			t.Errorf("pause %d is %s, want about %s (all %v)", i, pauses[i], w, pauses)
		}
	}
	if d := s.Down(); len(d) != 1 || d[1] < 30*time.Second {
		t.Fatalf("the crash must stay listed while the instance is down: %v", d)
	}
	r.mu.Lock()
	r.failing[1] = nil
	r.mu.Unlock()
	r.advance(30 * time.Second)
	s.Step(ctx)
	if r.startsOf(1) != 1 {
		t.Fatalf("the start that works was not made: %d", r.startsOf(1))
	}
	if len(s.Down()) != 0 {
		t.Fatalf("the crash is listed after the instance runs: %v", s.Down())
	}
}

// The crash stays known after its proof is gone (a zombie postmaster: the first look at whether the instance runs removes the lock file), and a gate
// that holds the start back on purpose is asked again at every look, without a growing pause, so that the start follows the opening of the gate.
func TestACrashStaysKnownAndAHeldStartFollowsTheGate(t *testing.T) {
	r := newRig()
	s := r.supervisor()
	ctx := context.Background()
	r.crash(1)
	r.failing[1] = errHeld
	s.Step(ctx)
	r.mu.Lock()
	r.crashed[1] = false // the proof is gone; the instance is still down
	r.mu.Unlock()
	for i := 0; i < 3; i++ {
		r.advance(2 * time.Second)
		s.Step(ctx)
	}
	if len(s.Down()) != 1 {
		t.Fatalf("the crash was forgotten while the instance is down: %v", s.Down())
	}
	if len(r.notes) != 0 {
		t.Fatalf("a gate that holds an instance back is not a failure: %v", r.notes)
	}
	r.mu.Lock()
	r.failing[1] = nil // the marker is gone
	r.mu.Unlock()
	r.advance(2 * time.Second)
	if got := s.Step(ctx); len(got) != 1 || r.startsOf(1) != 1 {
		t.Fatalf("the start did not follow the gate: %v starts=%d", got, r.startsOf(1))
	}
}

// A group whose lease this server does not hold is not started by the supervisor: the lease manager decides (the lease may be lost, or a failover may be
// moving the group).
func TestAGroupWithoutItsLeaseIsNotStarted(t *testing.T) {
	r := newRig()
	r.allowed[1] = false
	s := r.supervisor()
	r.crash(1)
	s.Step(context.Background())
	if r.startsOf(1) != 0 {
		t.Fatal("a primary was started without its lease")
	}
	r.mu.Lock()
	r.allowed[1] = true
	r.mu.Unlock()
	s.Step(context.Background())
	if r.startsOf(1) != 1 {
		t.Fatal("the primary was not started when the lease was held")
	}
}

// An instance that stops being a primary (a failover turned it into a standby) is not judged by what it was.
func TestAnInstanceThatIsNoPrimaryAnyMoreIsForgotten(t *testing.T) {
	r := newRig()
	s := r.supervisor()
	r.crash(1)
	r.mu.Lock()
	r.allowed[1] = false
	r.mu.Unlock()
	s.Step(context.Background())
	if len(s.Down()) != 1 {
		t.Fatal("the crash must be known")
	}
	r.mu.Lock()
	delete(r.groups, 1)
	r.mu.Unlock()
	s.Step(context.Background())
	if len(s.Down()) != 0 {
		t.Fatalf("a standby is listed as a crashed primary: %v", s.Down())
	}
}
