// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"errors"
	"os"
	"strings"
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
	unused := func(context.Context, string, bool) error { return nil }
	recorded := func(s *mserver) bool { _, ok := readClaim(s.m.c.Dir, mg); return ok }
	no := func(w *world, s *mserver, epoch int64, name string, f func(context.Context, string, bool) error) {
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
	if claimed, err := s0.m.RetakeUnused(ctx, mg, e, func(_ context.Context, owner string, _ bool) error { asked = owner; return errors.New("no answer") }); claimed || err == nil || recorded(s0) || asked != "s1" {
		t.Fatalf("no answer of the candidate: %t %v, asked %q", claimed, err, asked)
	}
	w.ticks(10)
	if s0.m.Holds(mg) {
		t.Fatal("held server got the lease")
	}

	// An old or wrong epoch does nothing and asks nobody.
	never := func(context.Context, string, bool) error { t.Fatal("asked"); return nil }
	no(w, s0, e-1, "an older epoch", never)
	no(w, s0, e+1, "an epoch nobody has", never)
	keep := s0.dir.epoch
	s0.dir.epoch = e
	no(w, s0, e, "a directory that has the epoch already", never)
	s0.dir.epoch = keep

	// A newer promotion that began while the candidate was asked: the request is void.
	w2, a, b, e2 := overtaken(t)
	no(w2, a, e2, "a newer epoch during the question", func(ctx context.Context, _ string, _ bool) error {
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

// More than one epoch since this directory: the check is told that another server than the owner may have promoted, and the take back of the
// resume path needs every other member in the list of standbys.
func TestRetakeAfterTwoEpochs(t *testing.T) {
	ctx := context.Background()
	recorded := func(s *mserver) bool { _, ok := readClaim(s.m.c.Dir, mg); return ok }
	w, s0, s1, e := overtaken(t)
	var only []bool
	refuse := func(_ context.Context, _ string, onlyOwner bool) error {
		only = append(only, onlyOwner)
		return errors.New("no")
	}
	_, _ = s0.m.RetakeUnused(ctx, mg, e, refuse)
	if h := s0.m.HeldReason(); !strings.Contains(h, "Not taken back on its own: no") {
		t.Fatalf("the held reason: %q", h)
	}
	if _, err := s1.m.TakeEpoch(ctx, mg); err != nil {
		t.Fatal(err)
	}
	w.ticks(5)
	_, _ = s0.m.RetakeUnused(ctx, mg, e+1, refuse)
	if len(only) != 2 || !only[0] || only[1] {
		t.Fatalf("only the owner: %v", only)
	}
	if err := s0.m.Retake(ctx, mg, top(t, s0), []string{"s1"}, nil); err == nil || recorded(s0) {
		t.Fatalf("taken back although s2 is silent: %v", err)
	}
	if err := s0.m.Retake(ctx, mg, top(t, s0), []string{"s2", "s1"}, nil); err != nil || !recorded(s0) {
		t.Fatalf("not taken back although every other member shows a standby: %v", err)
	}
	w.drain()

	// one epoch: the owner alone is enough
	w, s0, _, _ = overtaken(t)
	if err := s0.m.Retake(ctx, mg, top(t, s0), []string{"s1"}, nil); err != nil || !recorded(s0) {
		t.Fatalf("one epoch: %v", err)
	}
	w.drain()
}

// Review of the retake: two servers can record the same epoch number, one only on its own grantor and one by majority, and only the second can
// have promoted. An owner that a majority does not record cannot vouch for the others: the server stays held while another one is silent.
func TestRetakeTieOfOneEpoch(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0, s1, s2 := w.servers["s0"], w.servers["s1"], w.servers["s2"]
	e := s0.dir.epoch + 1
	w.crash(s0)
	w.clk.Advance(2*dur + 2*margin)
	for _, x := range []struct {
		g   *Grantor
		who string
	}{{s2.g, "s2"}, {s1.g, "s1"}, {s0.g, "s1"}} {
		if r, err := x.g.Decide(x.who, Request{Group: mg, Epoch: e, Claim: true, DurationMs: dur.Milliseconds()}, dur); !r.Granted || err != nil {
			t.Fatal(r, err)
		}
	}
	w.crash(s1) // the server that a majority records, and that may have promoted and written
	w.clk.Advance(2*dur + 2*margin)
	w.boot(s0)
	w.ticks(10)
	for range 40 {
		claimed, _ := s0.m.RetakeUnused(ctx, mg, e, func(_ context.Context, owner string, onlyOwner bool) error {
			if onlyOwner {
				t.Fatalf("%s is taken for the only server that can have promoted", owner)
			}
			return errors.New("s1 is silent")
		})
		if claimed {
			t.Fatal("claimed")
		}
		if err := s0.m.Retake(ctx, mg, top(t, s0), []string{"s2"}, nil); err == nil {
			if _, ok := readClaim(s0.m.c.Dir, mg); ok {
				t.Fatal("the resume path claimed")
			}
		}
	}
	w.drain()
}

// A server without an instance of the group is no hindrance; a refusal is an error, never a silent nil, and a claim made by the operator ends it.
func TestRetakeWithAServerWithoutAnInstance(t *testing.T) {
	ctx := context.Background()
	recorded := func(s *mserver) bool { _, ok := readClaim(s.m.c.Dir, mg); return ok }
	w, s0, s1, _ := overtaken(t)
	e, err := s1.m.TakeEpoch(ctx, mg)
	if err != nil {
		t.Fatal(err)
	}
	w.ticks(5)
	if err := s0.m.Retake(ctx, mg, top(t, s0), nil, nil); err == nil || recorded(s0) {
		t.Fatalf("no server shows a standby: %v", err)
	}
	if err := s0.m.Retake(ctx, mg, top(t, s0), []string{"s1"}, nil); err == nil || recorded(s0) {
		t.Fatalf("s2 is silent: %v", err)
	}
	if err := s0.m.Retake(ctx, mg, top(t, s0), []string{"s1"}, []string{"s2"}); err != nil || !recorded(s0) {
		t.Fatalf("s2 keeps no instance: %v", err)
	}
	// the operator's claim (kingresd -take-epoch) ends the refusal although nobody shows a standby
	if err := os.Remove(MarkerPath(s0.m.c.Dir, ClaimMarker, mg)); err != nil {
		t.Fatal(err)
	}
	if err := ClaimEpoch(s0.m.c.Dir, mg, Claim{At: e, Forced: true, Made: s0.m.now()}); err != nil {
		t.Fatal(err)
	}
	if err := s0.m.Retake(ctx, mg, top(t, s0), nil, nil); err != nil {
		t.Fatalf("after the operator's claim: %v", err)
	}
	w.drain()
}

// A hand-over that is not undone because the group cannot be taken back is named, although the group was given up.
func TestARefusedTakeBackOfAGivenUpGroupIsHeld(t *testing.T) {
	ctx := context.Background()
	w, s0, _, _ := overtaken(t)
	if _, err := s0.m.Transfer(ctx, mg, "s1"); err != nil {
		s0.m.mu.Lock()
		s0.m.relinq[mg] = true
		s0.m.mu.Unlock()
	}
	if err := s0.m.Retake(ctx, mg, top(t, s0), nil, nil); err == nil {
		t.Fatal("no refusal")
	}
	held := s0.m.Held()
	if len(held) != 1 || held[0].Group != mg || !strings.Contains(held[0].Reason, "did not show its standby") {
		t.Fatalf("held: %+v", held)
	}
	if err := s0.m.Retake(ctx, mg, top(t, s0), []string{"s1"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, h := range s0.m.Held() {
		if strings.Contains(h.Reason, "did not show") {
			t.Fatalf("the refusal stays: %+v", h)
		}
	}
	w.drain()
}
