// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"testing"
)

// The claim of a retake is void when the owner of the newer epoch renews after it was made (issue 120: the lease of a bootstrap that was given up was still being
// renewed). Once it is let go of, asking again takes the group back.
func TestARetakeThatWasVoidedSucceedsTheNextTime(t *testing.T) {
	ctx := context.Background()
	w, s0, s1, e := overtaken(t)
	if err := s1.m.Adopt(mg, AdoptHolder); err != nil {
		t.Fatal(err)
	}
	w.ticks(10)
	if err := s0.m.Retake(ctx, mg, top(t, s0), []string{"s1"}, nil); err != nil {
		t.Fatal(err)
	}
	w.ticks(30)
	if _, ok := readClaim(s0.m.c.Dir, mg); ok || s0.dir.epoch >= e || s0.m.Holds(mg) {
		t.Fatalf("the claim is not void: claim %v epoch %d holds %v", ok, s0.dir.epoch, s0.m.Holds(mg))
	}
	s1.m.Unadopt(mg)
	w.ticks(20)
	if err := s0.m.Retake(ctx, mg, top(t, s0), []string{"s1"}, nil); err != nil {
		t.Fatal(err)
	}
	w.ticks(30)
	if s0.dir.epoch <= e || !s0.m.Holds(mg) {
		t.Fatalf("not taken back: epoch %d holds %v why %q", s0.dir.epoch, s0.m.Holds(mg), s0.m.HeldReason())
	}
	w.drain()
}

// top is what the records say now, as a caller reads them before it asks the servers.
func top(t testing.TB, s *mserver) EpochRecord {
	r, err := s.m.Top(context.Background(), mg)
	if err != nil {
		return EpochRecord{}
	}
	return r
}

// The proof is taken, then a new promotion takes an epoch: the retake that rests on the proof claims nothing, and neither does one that names no epoch.
func TestARetakeClaimsOnlyTheEpochItsProofSaw(t *testing.T) {
	ctx := context.Background()
	w, s0, s1, _ := overtaken(t)
	proven := top(t, s0)
	if err := s1.m.Adopt(mg, AdoptHolder); err != nil {
		t.Fatal(err)
	}
	w.ticks(20)
	if _, err := s1.m.TakeEpoch(ctx, mg); err != nil {
		t.Fatal(err)
	}
	w.ticks(5)
	for name, p := range map[string]EpochRecord{"older": proven, "none": {}, "other owner": {Epoch: top(t, s0).Epoch, Owner: "s2"}} {
		if err := s0.m.Retake(ctx, mg, p, []string{"s1"}, []string{"s2"}); err == nil {
			t.Fatalf("%s: taken back", name)
		}
		if _, ok := readClaim(s0.m.c.Dir, mg); ok {
			t.Fatalf("%s: claimed", name)
		}
	}
	w.drain()
}

// Why a group was not taken back is forgotten when its hold ends in another way: a later hand-over does not show an old reason.
func TestTheReasonOfARefusedRetakeEndsWithTheHold(t *testing.T) {
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	m := w.servers["s0"].m
	for name, end := range map[string]func() error{
		"unrelinquish": func() error { return m.Unrelinquish(mg) },
		"adopt":        func() error { return m.Adopt(mg, AdoptFence) },
	} {
		m.setRetakeWhy(mg, "old")
		if err := end(); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		why := m.retakeWhy[mg]
		m.mu.Unlock()
		if why != "" {
			t.Fatalf("%s keeps %q", name, why)
		}
	}
	w.drain()
}
