// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
)

// The clauses of the epoch rule one by one (ADR 0091); the model test runs them together.
func TestGrantorEpochClauses(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	g, err := NewGrantor(clk, margin, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ask := func(holder string, req Request) Reply {
		req.Group, req.DurationMs = mg, dur.Milliseconds()
		r, err := g.Decide(holder, req, dur)
		if err != nil {
			t.Fatal(err)
		}
		clk.Advance(3 * (dur + margin))
		return r
	}
	if ask("a", Request{Epoch: 3}).Granted {
		t.Fatal("a blank grantor took an epoch nobody holds a majority for")
	}
	if !ask("a", Request{Epoch: 3, Held: true}).Granted {
		t.Fatal("a holder of a majority")
	}
	if ask("b", Request{Epoch: 3}).Granted {
		t.Fatal("an equal epoch of another server")
	}
	if ask("a", Request{Epoch: 2, Claim: true}).Granted {
		t.Fatal("a lower epoch")
	}
	if !ask("a", Request{Epoch: 3}).Granted || !ask("b", Request{Epoch: 4}).Granted {
		t.Fatal("the owner, and a higher epoch")
	}
	for _, e := range []int64{9, 5} {
		if err := g.Learn([]GroupRecord{{Group: mg, Epoch: e, Owner: "a"}}, []string{"a", "b"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := g.Epochs()[mg].Epoch; got != 9 {
		t.Fatalf("Learn lowered the record to %d", got)
	}
}

// What needs a majority does not count servers before 0.6.0, grantors without records, or servers that are down.
func TestEpochMajorities(t *testing.T) {
	ctx := context.Background()
	running := func() (*world, *mserver) {
		w := newWorld(t, 1, 3, false, false)
		w.ticks(10)
		s0 := w.servers["s0"]
		if s0.dir.epoch == 0 {
			t.Fatal("the rule is not on")
		}
		return w, s0
	}

	w, s0 := running()
	w.servers["s1"].legacy, w.servers["s2"].legacy = true, true
	if e, err := s0.m.TakeEpoch(ctx, mg); err == nil || !strings.Contains(err.Error(), "recorded") {
		t.Fatalf("two servers that keep no epochs: %d %v", e, err)
	}
	w.drain()

	w, s0 = running()
	for _, n := range []string{"s1", "s2"} {
		w.servers[n].g.blank, w.servers[n].g.epochs = true, map[int32]EpochRecord{}
	}
	if _, err := s0.m.Records(ctx, w.members); err == nil {
		t.Fatal("records of one of three")
	}
	if _, err := s0.m.Highest(ctx, mg, false); err == nil {
		t.Fatal("the highest epoch from one of three")
	}
	w.drain()

	w, s0 = running()
	w.crash(w.servers["s1"])
	w.crash(w.servers["s2"])
	if _, err := s0.m.Records(ctx, w.members); err == nil {
		t.Fatal("records without a majority")
	}
	if _, err := s0.m.TakeEpoch(ctx, mg); err == nil {
		t.Fatal("an epoch without a majority")
	}
	w.drain()
}

// A lease is for one epoch of the directory: after another one nothing starts under it and no server without records takes its word.
func TestLeaseIsForOneEpoch(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0 := w.servers["s0"]
	if req := s0.m.roundRequest(ctx, mg, w.members); !req.Held {
		t.Fatal("the holder of a majority does not say so")
	}
	s0.dir.epoch++
	s0.dir.running = false
	if req := s0.m.roundRequest(ctx, mg, w.members); req.Held {
		t.Fatal("held, for an epoch the lease was not won for")
	}
	if err := s0.m.StartIfHeld(ctx, mg, func(context.Context) error { t.Fatal("started"); return nil }); err == nil {
		t.Fatal("no error")
	}
	w.drain()
}

// A higher epoch: the old primary stops asking for a while, a claim of the old state is void, and only a proven standby's epoch is taken back.
func TestOvertakenByAHigherEpoch(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0 := w.servers["s0"]
	own := s0.dir.epoch
	for _, n := range []string{"s1", "s2"} {
		if err := w.servers[n].g.Learn([]GroupRecord{{Group: mg, Epoch: own + 5, Owner: "s1"}}, w.members); err != nil {
			t.Fatal(err)
		}
	}
	// Renewed at once, while the old lease still runs: the higher epoch alone stops the primary.
	s0.m.Renew(ctx)
	s0.m.wg.Wait()
	s0.m.fl.waitAll()
	if s0.dir.running {
		t.Fatal("a superseded primary kept running")
	}
	if st := s0.m.groups[mg]; st == nil || st.quietUntil <= w.clk.Mono() {
		t.Fatal("no quiet time")
	}
	if err := s0.m.Retake(ctx, mg, top(t, s0), []string{"s2"}, nil); err == nil {
		t.Fatal("no refusal")
	}
	if _, ok := readClaim(s0.m.c.Dir, mg); ok {
		t.Fatal("the epoch of a server that was not shown to be a standby was claimed over")
	}
	if err := ClaimEpoch(s0.m.c.Dir, mg, Claim{At: own, Made: w.now()}); err != nil {
		t.Fatal(err)
	}
	req := Request{Group: mg, Epoch: own}
	s0.m.applyClaim(ctx, w.members, &req)
	if _, ok := readClaim(s0.m.c.Dir, mg); ok || req.Claim || s0.dir.epoch != own {
		t.Fatalf("a claim older than the other server's epoch: %+v, directory %d", req, s0.dir.epoch)
	}
	w.drain()
}

// A claim lives for a bounded time, waits while the recorded owner holds a lease and is void once that owner renewed after it.
func TestClaimLife(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s1 := w.servers["s1"]
	s1.dir.signal, s1.dir.primary = false, true // a directory that may be claimed for
	apply := func(c Claim) (Request, bool) {
		if err := ClaimEpoch(s1.m.c.Dir, mg, c); err != nil {
			t.Fatal(err)
		}
		req := Request{Group: mg}
		s1.m.applyClaim(ctx, w.members, &req)
		_, kept := readClaim(s1.m.c.Dir, mg)
		return req, kept
	}
	top := w.servers["s0"].dir.epoch
	if req, kept := apply(Claim{At: top, Made: w.now().Add(-ClaimLife - time.Second)}); req.Claim || kept {
		t.Fatalf("expired: %+v %t", req, kept)
	}
	if req, kept := apply(Claim{At: top, Made: w.now().Add(time.Hour)}); req.Claim || kept {
		t.Fatalf("made in the future: %+v %t", req, kept)
	}
	s1.m.started = w.now().Add(-time.Hour)
	if req, kept := apply(Claim{At: top, Made: w.now()}); req.Claim || !kept || s1.m.claimWhy[mg] == "" {
		t.Fatalf("the owner holds a lease: %+v %t %q", req, kept, s1.m.claimWhy[mg])
	}
	if req, kept := apply(Claim{At: top, Made: w.now().Add(-dur - margin - 3*time.Second)}); req.Claim || kept {
		t.Fatalf("the owner renewed after it: %+v %t", req, kept)
	}
	if req, _ := apply(Claim{At: top, Made: w.now(), Overrule: true}); !req.Claim || req.Epoch != top+1 {
		t.Fatalf("overruled: %+v", req)
	}
	w.drain()
}

// The rule is never switched on while a hand-over or a failover of the group is under way.
func TestNoActivationDuringAHandOver(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0 := w.servers["s0"]
	s0.dir.epoch = 0
	if err := s0.m.Adopt(mg, AdoptFence); err != nil {
		t.Fatal(err)
	}
	s0.m.wonData(ctx, mg, Request{Group: mg})
	if _, ok := readClaim(s0.m.c.Dir, mg); ok {
		t.Fatal("activated during an adoption")
	}
	w.drain()

	w = newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0 = w.servers["s0"]
	s0.dir.epoch = 0
	s0.m.wonData(ctx, mg, Request{Group: mg})
	if _, ok := readClaim(s0.m.c.Dir, mg); !ok {
		t.Fatal("not activated otherwise")
	}
	w.drain()
}

// A server that left the cluster keeps nothing of it and counts again only once it is told.
func TestForget(t *testing.T) {
	g, err := NewGrantor(clock.NewFake(time.Unix(0, 0)), margin, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Learn([]GroupRecord{{Group: mg, Epoch: 4, Owner: "a"}}, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := g.Forget(); err != nil {
		t.Fatal(err)
	}
	if !g.Blank() || len(g.Epochs()) != 0 || len(g.Told()) != 0 {
		t.Fatalf("%v %v %v", g.Blank(), g.Epochs(), g.Told())
	}
}

// What a grantor answered it still knows after a restart: the epochs, their owners and the members it was told.
func TestEpochRecordsSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	clk := clock.NewFake(time.Unix(0, 0))
	g, err := NewGrantor(clk, margin, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Learn(nil, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if r, err := g.Decide("a", Request{Group: mg, DurationMs: dur.Milliseconds(), Epoch: 6, Claim: true}, dur); err != nil || !r.Granted {
		t.Fatal(r, err)
	}
	if g, err = NewGrantor(clk, margin, dir); err != nil {
		t.Fatal(err)
	}
	if got := g.Epochs()[mg]; got != (EpochRecord{Epoch: 6, Owner: "a"}) || !slices.Equal(g.Told(), []string{"a", "b"}) || g.Blank() {
		t.Fatalf("%+v %v %v", got, g.Told(), g.Blank())
	}
}

// The start the manager itself makes after it won a lease has the same guard.
func TestOwnStartNeedsTheLeaseOfTheEpoch(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0 := w.servers["s0"]
	s0.dir.epoch++
	s0.dir.running = false
	if err := writeMarker(s0.m.c.Dir, WaitMarker, mg, "waiting"); err != nil {
		t.Fatal(err)
	}
	s0.m.startPrimary(ctx, mg, false)
	if s0.dir.running || !markerExists(s0.m.c.Dir, WaitMarker, mg) {
		t.Fatal("started, or the marker is gone")
	}
	w.drain()
}

// An expired claim is dropped even when it may overrule; the activation goes above what an earlier time recorded; a restore's claim that
// could not be made is made once a majority answers.
func TestClaimEdges(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0 := w.servers["s0"]
	old := Claim{At: s0.dir.epoch, Made: w.now().Add(-ClaimLife - time.Second), Overrule: true}
	if err := ClaimEpoch(s0.m.c.Dir, mg, old); err != nil {
		t.Fatal(err)
	}
	req := Request{Group: mg}
	s0.m.applyClaim(ctx, w.members, &req)
	if _, kept := readClaim(s0.m.c.Dir, mg); kept || req.Claim {
		t.Fatalf("an expired claim: %+v %t", req, kept)
	}
	w.drain()

	w = newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0 = w.servers["s0"]
	for _, n := range w.members {
		if err := w.servers[n].g.Learn([]GroupRecord{{Group: mg, Epoch: 9, Owner: "s1"}}, w.members); err != nil {
			t.Fatal(err)
		}
	}
	s0.dir.epoch = 0
	s0.m.wonData(ctx, mg, Request{Group: mg})
	req = Request{Group: mg}
	s0.m.applyClaim(ctx, w.members, &req)
	if !req.Claim || req.Epoch != 10 {
		t.Fatalf("the activation: %+v %q", req, s0.m.claimWhy[mg])
	}
	w.drain()

	w = newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0 = w.servers["s0"]
	w.crash(w.servers["s1"])
	w.crash(w.servers["s2"])
	s0.m.ClaimRestored(ctx, mg)
	if _, ok := readClaim(s0.m.c.Dir, mg); ok {
		t.Fatal("claimed without a majority")
	}
	w.boot(w.servers["s1"])
	w.boot(w.servers["s2"])
	s0.m.RetryRestored(ctx)
	if _, ok := readClaim(s0.m.c.Dir, mg); !ok {
		t.Fatal("not claimed again")
	}
	w.drain()
}
