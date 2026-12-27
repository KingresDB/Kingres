// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"errors"
	"testing"
)

// overtaken is a world in which s0, the old primary, is away, s1 has taken the next epoch for a promotion, and s0 is back and held.
func overtaken(t *testing.T) (*world, *mserver, *mserver, int64) {
	t.Helper()
	ctx := context.Background()
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0, s1 := w.servers["s0"], w.servers["s1"]
	own := s0.dir.epoch
	w.crash(s0)
	w.ticks(20)
	e, err := s1.m.TakeEpoch(ctx, mg)
	if err != nil || e != own+1 {
		t.Fatalf("the candidate's epoch: %d %v", e, err)
	}
	w.boot(s0)
	w.ticks(10)
	if s0.m.Holds(mg) || s0.dir.running {
		t.Fatal("the old primary is not held")
	}
	return w, s0, s1, e
}

func TestRetakeUnused(t *testing.T) {
	ctx := context.Background()
	unused := func(context.Context, string) error { return nil }
	recorded := func(s *mserver) bool { _, ok := readClaim(s.m.c.Dir, mg); return ok }
	no := func(w *world, s *mserver, epoch int64, name string, f func(context.Context, string) error) {
		t.Helper()
		claimed, _ := s.m.RetakeUnused(ctx, mg, epoch, f)
		if claimed || recorded(s) {
			t.Fatalf("%s: claimed", name)
		}
		w.drain()
	}

	// A promotion that cannot be excluded: the server stays held.
	w, s0, _, e := overtaken(t)
	asked := ""
	if claimed, err := s0.m.RetakeUnused(ctx, mg, e, func(_ context.Context, owner string) error { asked = owner; return errors.New("no answer") }); claimed || err == nil || recorded(s0) || asked != "s1" {
		t.Fatalf("no answer of the candidate: %t %v, asked %q", claimed, err, asked)
	}
	w.ticks(10)
	if s0.m.Holds(mg) {
		t.Fatal("held server got the lease")
	}

	// An old or wrong epoch does nothing and asks nobody.
	never := func(context.Context, string) error { t.Fatal("asked"); return nil }
	no(w, s0, e-1, "an older epoch", never)
	no(w, s0, e+1, "an epoch nobody has", never)
	keep := s0.dir.epoch
	s0.dir.epoch = e
	no(w, s0, e, "a directory that has the epoch already", never)
	s0.dir.epoch = keep

	// A newer promotion that began while the candidate was asked: the request is void.
	w2, a, b, e2 := overtaken(t)
	no(w2, a, e2, "a newer epoch during the question", func(ctx context.Context, _ string) error {
		if _, err := b.m.TakeEpoch(ctx, mg); err != nil {
			t.Fatal(err)
		}
		return nil
	})

	// Nothing was promoted: one claim, whoever asks and however often, and the lease follows from a majority.
	claimed, err := s0.m.RetakeUnused(ctx, mg, e, unused)
	if !claimed || err != nil {
		t.Fatalf("retake: %t %v", claimed, err)
	}
	if again, err := s0.m.RetakeUnused(ctx, mg, e, never); again || err != nil {
		t.Fatalf("a second request: %t %v", again, err)
	}
	w.ticks(20)
	if !s0.m.Holds(mg) || s0.dir.epoch != e+1 {
		t.Fatalf("not taken back: holds %t, epoch %d want %d", s0.m.Holds(mg), s0.dir.epoch, e+1)
	}
	if again, _ := s0.m.RetakeUnused(ctx, mg, e, never); again || recorded(s0) {
		t.Fatal("a repeated request after the claim was granted")
	}

	// The old task's late promotion: the candidate cannot take an epoch while the old primary holds the lease, so it never reaches
	// pg_promote, and it does not hold the lease either (the last check before pg_promote).
	s1 := w.servers["s1"]
	if got, err := s1.m.TakeEpoch(ctx, mg); err == nil {
		t.Fatalf("a late promotion took epoch %d", got)
	}
	if s1.m.Holds(mg) {
		t.Fatal("the candidate holds the lease")
	}
	w.drain()
}
