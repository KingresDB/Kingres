// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"slices"
	"testing"
)

type fakeReverter struct {
	busy, up, signal bool
	did              []string
}

func (f *fakeReverter) Unpromoted() []Unpromoted                   { return []Unpromoted{{ID: 1, Group: mg}} }
func (f *fakeReverter) Busy(int32) bool                            { return f.busy }
func (f *fakeReverter) Lock(context.Context) (func(), error)       { return func() {}, nil }
func (f *fakeReverter) Running(context.Context, int) (bool, error) { return f.up, nil }
func (f *fakeReverter) StandbySignal(int) bool                     { return f.signal }
func (f *fakeReverter) Stop(context.Context, int) error            { f.did = append(f.did, "stop"); return nil }
func (f *fakeReverter) MakeStandby(int) error                      { f.did = append(f.did, "standby"); return nil }
func (f *fakeReverter) Start(context.Context, int) error           { f.did = append(f.did, "start"); return nil }

// A directory is made a standby again only while no promotion is under way, and the instance is stopped before it is looked at.
func TestRevertUnpromoted(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, 3, false, false)
	m := w.servers["s0"].m
	run := func(f *fakeReverter, want ...string) {
		t.Helper()
		m.RevertUnpromoted(ctx, f)
		if !slices.Equal(f.did, want) {
			t.Fatalf("%+v: %v, want %v", *f, f.did, want)
		}
	}
	run(&fakeReverter{up: true, signal: true}, "stop", "standby", "start")
	run(&fakeReverter{signal: true}, "standby")
	run(&fakeReverter{up: true}, "stop", "start") // the promotion finished while the instance was stopped
	run(&fakeReverter{busy: true, up: true, signal: true})
	if err := m.Adopt(mg, AdoptFence); err != nil {
		t.Fatal(err)
	}
	run(&fakeReverter{up: true, signal: true})
	w.drain()
}

// What a lease that was lost, or a one-server list, still says about a directory with an epoch.
func TestHeldSaysOnlyWhatIsValid(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0 := w.servers["s0"]
	s0.m.mu.Lock()
	s0.m.groups[mg].lost = true
	s0.m.mu.Unlock()
	if s0.m.roundRequest(ctx, mg, w.members).Held {
		t.Fatal("held, after the lease was lost")
	}
	s0.m.mu.Lock()
	delete(s0.m.groups, mg)
	s0.m.mu.Unlock()
	if s0.m.roundRequest(ctx, mg, []string{"s0"}).Held {
		t.Fatal("a directory with an epoch was once in a larger cluster: a list of one says nothing")
	}
	w.drain()
}

type fakeInstance struct{ up, stopped bool }

func (f *fakeInstance) Running(context.Context) (bool, error) { return f.up, nil }
func (f *fakeInstance) Start(context.Context) error           { return nil }
func (f *fakeInstance) StopImmediate(context.Context) error   { f.up, f.stopped = false, true; return nil }

// A directory that is no primary for the lease, a promotion that may not have finished, is stopped by a fence all the same.
func TestFenceStopsAnUnfinishedPromotion(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s1 := w.servers["s1"]
	other := &fakeInstance{up: true}
	s1.m.c.FenceAlso = func(int32) []Instance { return []Instance{other} }
	if err := s1.m.Fence(ctx, mg); err != nil || !other.stopped {
		t.Fatalf("%v %t", err, other.stopped)
	}
	w.drain()
}
