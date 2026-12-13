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
