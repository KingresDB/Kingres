// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"sync/atomic"

	"context"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"log/slog"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// Review rev25mir H4 and M1: cdc.runnerMaxRestarts is enforced over an hour.
func TestRestartLimiterCountsAnHour(t *testing.T) {
	var l restartLimiter
	t0 := time.Now()
	for i := 0; i < 3; i++ {
		if l.failed(t0.Add(time.Duration(i)*time.Minute), 3) {
			t.Fatalf("failure %d is within the limit", i+1)
		}
	}
	if !l.failed(t0.Add(4*time.Minute), 3) {
		t.Fatal("the fourth failure in an hour exceeds a limit of three")
	}
	// the old ones fall out of the window
	if l.failed(t0.Add(3*time.Hour), 3) {
		t.Fatal("a failure after the window starts a new count")
	}
}

type listOnly struct{ ms []cdcstore.Mirror }

func (l listOnly) ListMirrors(context.Context) ([]cdcstore.Mirror, error) { return l.ms, nil }

// Review rev25mir M1: cdc.maxMirrors bounds the runners.
func TestSupervisorStartsNoMoreRunnersThanMaxMirrors(t *testing.T) {
	started := 0
	s := &Supervisor{
		Records: listOnly{[]cdcstore.Mirror{{ID: 1, State: "streaming"}, {ID: 2, State: "streaming"}, {ID: 3, State: "streaming"}}},
		Log:     slog.Default(), MaxMirrors: func(context.Context) int { return 2 },
		Runner: func(context.Context, cdcstore.Mirror) (*Runner, error) { started++; return nil, nil },
	}
	if err := s.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Runner returning nil starts nothing, so count the asks: with no runs held the limit is not reached here; the limit is exercised through the runs map
	done := make(chan struct{})
	close(done)
	s.runs = map[int64]*runState{10: {cancel: func() {}, done: done}, 11: {cancel: func() {}, done: done}}
	started = 0
	if err := s.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if started != 0 {
		t.Fatalf("two runners are running and the limit is two: %d asks", started)
	}
}

func TestTheSlotObserverOfASourceWithoutASlotEnds(t *testing.T) {
	var calls atomic.Int32
	s := &Supervisor{
		Records:      listOnly{[]cdcstore.Mirror{{ID: 1, State: "streaming"}}},
		Log:          slog.Default(),
		ObserveEvery: 10 * time.Millisecond,
		Runner:       func(context.Context, cdcstore.Mirror) (*Runner, error) { return nil, nil },
		ObserveSlot: func(context.Context, cdcstore.Mirror) (cdcnative.SlotState, error) {
			calls.Add(1)
			return cdcnative.SlotState{}, ErrNoSlot
		},
	}
	if err := s.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	s.StopAll()
	if calls.Load() != 1 {
		t.Fatalf("asked %d times", calls.Load())
	}
}

// ADR 0086, decision 9: the capacity of the runner sidecar (MaxRunners) is counted over the mirrors that use a runner only; a native PostgreSQL mirror counts against MaxMirrors alone.
func TestSidecarCapacityCountsOnlyRunnerMirrors(t *testing.T) {
	asked := map[int64]bool{}
	jvm := map[int64]bool{10: true, 11: true, 2: true}
	s := &Supervisor{
		Records:    listOnly{[]cdcstore.Mirror{{ID: 10, State: "streaming"}, {ID: 11, State: "streaming"}, {ID: 1, State: "streaming"}, {ID: 2, State: "streaming"}}},
		Log:        slog.Default(),
		Runner:     func(_ context.Context, m cdcstore.Mirror) (*Runner, error) { asked[m.ID] = true; return nil, nil },
		UsesRunner: func(_ context.Context, m cdcstore.Mirror) bool { return jvm[m.ID] },
		MaxRunners: func(context.Context) int { return 2 },
	}
	s.runs = map[int64]*runState{
		10: {cancel: func() {}, done: make(chan struct{}), jvm: true},
		11: {cancel: func() {}, done: make(chan struct{}), jvm: true},
	}
	if err := s.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !asked[1] {
		t.Fatal("a native mirror must not wait for the capacity of the runners")
	}
	if asked[2] {
		t.Fatal("a mirror that needs a runner must wait while the two places are used")
	}
	// one place is free again
	delete(s.runs, 11)
	if err := s.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !asked[2] {
		t.Fatal("the mirror that waited is started when a place is free")
	}
}
