// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"errors"
	"os"
	"testing"
)

// handedOver is overtaken with the mark that a switchover left on the old primary: its rounds do not ask for the group.
func handedOver(t *testing.T) (*world, *mserver, *mserver, int64) {
	t.Helper()
	w, s0, s1, e := overtaken(t)
	if err := s0.m.Relinquish(mg); err != nil {
		t.Fatal(err)
	}
	return w, s0, s1, e
}

func unpromoted(context.Context, string, bool) error { return nil }

func marked(s *mserver) bool { return markerExists(s.m.c.Dir, RelinquishedMarker, mg) }

// The stuck state of issue 120: the claim is written and the mark of the hand-over is still there. The next request ends the mark after a fresh proof, keeps the
// claim, and the server comes free without a restart.
func TestARetakeEndsTheMarkOfAHandOver(t *testing.T) {
	ctx := context.Background()
	w, s0, _, e := handedOver(t)
	if err := ClaimEpoch(s0.m.c.Dir, mg, Claim{At: e, Made: s0.m.now()}); err != nil {
		t.Fatal(err)
	}
	before, _ := readClaim(s0.m.c.Dir, mg)
	w.ticks(20)
	if s0.m.Holds(mg) || !marked(s0) {
		t.Fatal("not the stuck state")
	}
	asked, only := 0, true
	ok, err := s0.m.RetakeUnused(ctx, mg, e, func(_ context.Context, _ string, onlyOwner bool) error { asked++; only = onlyOwner; return nil })
	if !ok || err != nil || asked != 1 || only || marked(s0) || s0.m.Relinquished(mg) {
		t.Fatalf("retake %t %v, asked %d, only the owner %t, mark %t", ok, err, asked, only, marked(s0))
	}
	if after, have := readClaim(s0.m.c.Dir, mg); !have || after.At != before.At {
		t.Fatalf("the claim: %v %v", after, have)
	}
	w.ticks(30)
	if !s0.m.Holds(mg) || s0.dir.epoch != e+1 {
		t.Fatalf("not taken back: holds %t epoch %d, %q", s0.m.Holds(mg), s0.dir.epoch, s0.m.HeldReason())
	}
	w.drain()
}

// clearClaim takes away the claim that the case before left, so that the next one is judged from a mark alone.
func clearClaim(t *testing.T, s *mserver) {
	t.Helper()
	if err := os.Remove(MarkerPath(s.m.c.Dir, ClaimMarker, mg)); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

// The mark stays without the proof, while a hand-over runs, and when it was written again during the proof.
func TestARetakeLeavesAMarkThatIsNotProvenOrNotTheSame(t *testing.T) {
	ctx := context.Background()
	w, s0, _, e := handedOver(t)
	if ok, err := s0.m.RetakeUnused(ctx, mg, e, func(context.Context, string, bool) error { return errors.New("s2 gives no answer") }); ok || err == nil || !marked(s0) {
		t.Fatalf("without an answer: %t %v", ok, err)
	}
	end := s0.m.HandOver(mg)
	if ok, err := s0.m.RetakeUnused(ctx, mg, e, func(context.Context, string, bool) error { t.Fatal("asked"); return nil }); ok || err != nil || !marked(s0) {
		t.Fatalf("during a hand-over: %t %v", ok, err)
	}
	end()
	for name, again := range map[string]func() error{"relinquish": func() error { return s0.m.Relinquish(mg) }, "hold back": func() error { return s0.m.HoldBack(mg) }} {
		clearClaim(t, s0)
		ok, err := s0.m.RetakeUnused(ctx, mg, e, func(context.Context, string, bool) error { return again() })
		if ok || err != nil || !marked(s0) {
			t.Fatalf("%s during the proof: %t %v, mark %t", name, ok, err, marked(s0))
		}
	}
	// A hand-over that begins during the proof and has not written yet.
	clearClaim(t, s0)
	var done func()
	ok, err := s0.m.RetakeUnused(ctx, mg, e, func(context.Context, string, bool) error { done = s0.m.HandOver(mg); return nil })
	if ok || err != nil || !marked(s0) {
		t.Fatalf("a hand-over began: %t %v", ok, err)
	}
	done()
	w.ticks(20)
	if s0.m.Holds(mg) {
		t.Fatal("the group was asked for with the mark there")
	}
	w.drain()
}

// kingresd killed between any two writes of the retake ends held and asked again; without a majority nothing starts.
func TestARetakeKilledBetweenItsWritesStaysHeldOrNeedsAMajority(t *testing.T) {
	for _, at := range []string{"retake:claimed", "retake:waitMarker", "retake:markRemoved"} {
		t.Run(at, func(t *testing.T) {
			ctx := context.Background()
			w, s0, s1, e := handedOver(t)
			s0.m.atStep = func(name string) {
				if name == at {
					panic("killed")
				}
			}
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("the step was not reached")
					}
				}()
				_, _ = s0.m.RetakeUnused(ctx, mg, e, unpromoted)
			}()
			// It comes back alone first: nothing starts on its own word.
			s2 := w.servers["s2"]
			w.crash(s0)
			w.crash(s1)
			w.crash(s2)
			w.boot(s0)
			w.ticks(30)
			if s0.m.Holds(mg) || s0.dir.running {
				t.Fatal("started without a majority")
			}
			w.boot(s1)
			w.boot(s2)
			w.ticks(30)
			// Held, and asked again as the leader does; a claim that was voided by another's renewal is made again.
			for i := 0; i < 3 && !s0.m.Holds(mg); i++ {
				if marked(s0) && s0.dir.running {
					t.Fatal("runs with the mark there")
				}
				if _, err := s0.m.RetakeUnused(ctx, mg, e, unpromoted); err != nil {
					t.Fatalf("asked again: %v", err)
				}
				w.ticks(30)
			}
			if !s0.m.Holds(mg) || s0.dir.epoch != e+1 {
				t.Fatalf("not taken back: holds %t epoch %d, %q", s0.m.Holds(mg), s0.dir.epoch, s0.m.HeldReason())
			}
			w.drain()
		})
	}
}

// Ending the mark allows nothing by itself: a server that did promote keeps the old primary held, mark or no mark.
func TestWithoutTheMarkAnOvertakenPrimaryStaysHeld(t *testing.T) {
	ctx := context.Background()
	w, s0, s1, _ := handedOver(t)
	if err := s1.m.Adopt(mg, AdoptHolder); err != nil {
		t.Fatal(err)
	}
	w.ticks(20)
	if _, err := s1.m.TakeEpoch(ctx, mg); err != nil {
		t.Fatal(err)
	}
	if err := s0.m.Unrelinquish(mg); err != nil {
		t.Fatal(err)
	}
	w.ticks(40)
	if s0.m.Holds(mg) || s0.dir.running {
		t.Fatal("the old primary runs after another server promoted")
	}
	w.drain()
}
