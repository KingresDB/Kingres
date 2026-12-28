// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"testing"
)

// promotedElsewhere moves the group from s0 to s1 as a promotion does: s0 is away, s1 takes the next epoch, the catalog names it and it renews
// the lease; s0 comes back. The copy of the catalog on s0 is not looked at by the lease package.
func promotedElsewhere(t *testing.T) (*world, *mserver, *mserver, *mserver) {
	t.Helper()
	w, s0, s1, e := overtaken(t)
	s1.dir.primary, s1.dir.signal, s1.dir.epoch, s1.dir.running = true, false, e, true
	s1.view, w.primary = s1.name, s1.name
	w.ticks(20)
	return w, s0, s1, w.servers["s2"]
}

func TestProveHolder(t *testing.T) {
	ctx := context.Background()
	t.Run("the primary", func(t *testing.T) {
		w := newWorld(t, 1, 3, false, false)
		w.ticks(10)
		for _, s := range w.servers {
			// The holder itself is granted its own dry run: it has no use for a proof.
			want := "s0"
			if s.name == "s0" {
				want = ""
			}
			if got := s.m.ProveHolder(ctx, mg); got != want {
				t.Fatalf("%s: %q, want %q", s.name, got, want)
			}
		}
		w.drain()
	})
	t.Run("after a promotion elsewhere", func(t *testing.T) {
		w, s0, _, s2 := promotedElsewhere(t)
		// s0 is the server whose copy of the catalog is old: it still has the lease state to go by. The old primary is never named.
		for _, s := range []*mserver{s0, s2} {
			if r, h := s.m.RecordedHolder(mg), s.m.ProveHolder(ctx, mg); r != "s1" || h != "s1" {
				t.Fatalf("%s: recorded %q proven %q, want s1", s.name, r, h)
			}
		}
		w.drain()
	})
	t.Run("a minority is no proof", func(t *testing.T) {
		w, s0, _, _ := promotedElsewhere(t)
		// s0 is cut off from the two others: its own grantor still names s1, which is one of three.
		for _, to := range []string{"s1", "s2"} {
			w.cuts[[2]string{"s0", to}] = true
		}
		if h := s0.m.ProveHolder(ctx, mg); h != "" {
			t.Fatalf("a server cut off proved %q", h)
		}
		w.drain()
	})
	t.Run("a superseded holder that is cut off wins nothing back", func(t *testing.T) {
		w := newWorld(t, 1, 3, false, false)
		w.ticks(10)
		s0, s1, s2 := w.servers["s0"], w.servers["s1"], w.servers["s2"]
		// s0 does not hear the others and they do not hear it; s1 is promoted.
		for _, o := range []string{"s1", "s2"} {
			w.cuts[[2]string{"s0", o}], w.cuts[[2]string{o, "s0"}] = true, true
		}
		w.ticks(20)
		if _, err := s1.m.TakeEpoch(ctx, mg); err != nil {
			t.Fatal(err)
		}
		if h := s0.m.ProveHolder(ctx, mg); h != "" {
			t.Fatalf("the cut-off old primary proved %q", h)
		}
		// It is back and asks: its own stale grantor is the only one that may still name it.
		clear(w.cuts)
		for _, s := range []*mserver{s0, s1, s2} {
			if h := s.m.ProveHolder(ctx, mg); h == "s0" {
				t.Fatalf("%s proved the superseded holder", s.name)
			}
		}
		w.drain()
	})
	t.Run("an old list of the catalog and an old list of the grantor need a majority each", func(t *testing.T) {
		w := newWorld(t, 1, 3, false, false)
		w.ticks(10)
		s2 := w.servers["s2"]
		// s2 was told of a larger cluster than its catalog names: two of three are no majority of five.
		if err := s2.g.Learn(nil, []string{"s0", "s1", "s2", "s3", "s4"}); err != nil {
			t.Fatal(err)
		}
		w.cuts[[2]string{"s2", "s1"}] = true
		if h := s2.m.ProveHolder(ctx, mg); h != "" {
			t.Fatalf("a minority of the told list proved %q", h)
		}
		clear(w.cuts)
		if err := s2.g.Learn(nil, []string{"s0", "s1", "s2"}); err != nil {
			t.Fatal(err)
		}
		if h := s2.m.ProveHolder(ctx, mg); h != "s0" {
			t.Fatalf("both lists agree: %q", h)
		}
		w.drain()
	})
	t.Run("a holder without the epoch is no primary", func(t *testing.T) {
		w := newWorld(t, 1, 3, false, false)
		w.ticks(10)
		s0, s2 := w.servers["s0"], w.servers["s2"]
		// The lease is handed to s1 before it is promoted: it holds it, and the epoch is still s0's.
		s0.dir.running = false
		if _, err := s0.m.Transfer(ctx, mg, "s1"); err != nil {
			t.Fatal(err)
		}
		if r, h := s2.m.RecordedHolder(mg), s2.m.ProveHolder(ctx, mg); r != "" || h != "" {
			t.Fatalf("a holder that took no epoch: recorded %q proven %q", r, h)
		}
		w.drain()
	})
	t.Run("an epoch recorded by one server only", func(t *testing.T) {
		w := newWorld(t, 1, 3, false, false)
		w.ticks(10)
		s0, s1 := w.servers["s0"], w.servers["s1"]
		// s1's own grantor alone records itself at a newer epoch: nobody else is moved by it, and it proves nothing.
		clk := w.clk
		clk.Advance(dur + margin + 1)
		if _, err := s1.g.Decide("s1", Request{Group: mg, DurationMs: dur.Milliseconds(), Epoch: s0.dir.epoch + 1, Claim: true}, dur); err != nil {
			t.Fatal(err)
		}
		if h := s1.m.ProveHolder(ctx, mg); h != "" {
			t.Fatalf("one record proved %q", h)
		}
		w.drain()
	})
}
