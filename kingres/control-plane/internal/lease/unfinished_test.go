// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"testing"
)

// epochTaken is a failover that stands between the role file and pg_promote: s0 down, s1 holds the lease and has taken the epoch.
func epochTaken(t *testing.T) (*world, *mserver, *mserver) {
	w := newWorld(t, 1, 3, false, false)
	s0, s1 := w.servers["s0"], w.servers["s1"]
	w.ticks(10)
	w.crash(s0)
	w.fo = &mfail{from: "s0", to: "s1"}
	w.step()
	w.ticks(12)
	w.step()
	if w.fo.step != 2 {
		t.Fatalf("no epoch taken: %v", w.trace)
	}
	return w, s0, s1
}

// A promotion that runs is stopped when its lease is lost.
func TestUnfinishedPromotionIsStopped(t *testing.T) {
	w, _, s1 := epochTaken(t)
	inflight := &stopRec{up: true}
	s1.m.c.FenceAlso = func(int32) []Instance { return []Instance{inflight} }
	for _, n := range w.members {
		if n != "s1" {
			w.cuts[[2]string{"s1", n}] = true
		}
	}
	w.ticks(20)
	if !inflight.stopped {
		t.Fatal("the running promotion was not stopped")
	}
	w.drain()
}

// The adoption of a candidate ends when the failover gives it up, and by itself when nobody can tell it; never while it is asked for, and
// never once the instance turned out to be promoted.
func TestCandidateAdoptionEnds(t *testing.T) {
	ctx := context.Background()
	w, _, s1 := epochTaken(t)
	s1.m.Touch(mg)
	s1.m.RevertUnpromoted(ctx, mrev{w, s1})
	if _, _, ok := s1.m.Adopted(mg); !ok || !s1.dir.primary {
		t.Fatal("ended while the failover is at work")
	}
	w.clk.Advance(s1.m.c.AdoptionIdle + dur)
	s1.m.Touch(mg)
	s1.m.RevertUnpromoted(ctx, mrev{w, s1})
	if _, _, ok := s1.m.Adopted(mg); !ok {
		t.Fatal("a touch did not keep it")
	}
	w.clk.Advance(s1.m.c.AdoptionIdle + dur)
	s1.m.RevertUnpromoted(ctx, mrev{w, s1})
	if _, _, ok := s1.m.Adopted(mg); ok || s1.dir.primary {
		t.Fatalf("not ended: %+v", *s1.dir)
	}
	w.drain()

	w, _, s1 = epochTaken(t)
	if ended, err := s1.m.EndHolder(ctx, mrev{w, s1}, mg); err != nil || !ended || s1.dir.primary {
		t.Fatalf("given up by the failover: %t %v %+v", ended, err, *s1.dir)
	}
	w.drain()

	w, _, s1 = epochTaken(t)
	s1.dir.signal = false // pg_promote finished
	if ended, err := s1.m.EndHolder(ctx, mrev{w, s1}, mg); err != nil || ended {
		t.Fatalf("a promoted instance: %t %v", ended, err)
	}
	w.drain()

	// The holder of a candidate that never took the role (it ended between the two).
	w = newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s1 = w.servers["s1"]
	if err := s1.m.Adopt(mg, AdoptHolder); err != nil {
		t.Fatal(err)
	}
	w.clk.Advance(s1.m.c.AdoptionIdle + dur)
	s1.m.RevertUnpromoted(ctx, mrev{w, s1})
	if _, _, ok := s1.m.Adopted(mg); ok {
		t.Fatal("a holder without a directory stays")
	}
	// The fence holder is the leader's: it is not ended here.
	if err := s1.m.Adopt(mg, AdoptFence); err != nil {
		t.Fatal(err)
	}
	w.clk.Advance(s1.m.c.AdoptionIdle + dur)
	s1.m.RevertUnpromoted(ctx, mrev{w, s1})
	if _, _, ok := s1.m.Adopted(mg); !ok {
		t.Fatal("the fence holder was ended")
	}
	w.drain()
}
