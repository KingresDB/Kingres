// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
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

// spyVoter looks at the manager while its requests are on the way.
type spyVoter struct {
	Voter
	look func(Request)
}

func (v spyVoter) Grant(ctx context.Context, to string, req Request) (Reply, error) {
	v.look(req)
	return v.Voter.Grant(ctx, to, req)
}

// A release and a transfer say that a hand-over runs for as long as they take: a retake ends no mark in the middle of one.
func TestAReleaseAndATransferAreHandOversWhileTheyRun(t *testing.T) {
	ctx := context.Background()
	for name, call := range map[string]func(*Manager) error{
		"release":  func(m *Manager) error { _, err := m.ReleaseGroup(ctx, mg); return err },
		"transfer": func(m *Manager) error { _, err := m.Transfer(ctx, mg, "s1"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, 1, 3, false, false)
			w.ticks(10)
			s0 := w.servers["s0"]
			s0.dir.running = false // a hand-over is made of a stopped primary
			var during, outside atomic.Int32
			s0.m.c.Voter = spyVoter{s0.m.c.Voter, func(r Request) {
				switch {
				case !r.Release && r.TransferTo == "":
				case s0.m.handingOver(mg):
					during.Add(1)
				default:
					outside.Add(1)
				}
			}}
			if err := call(s0.m); err != nil {
				t.Fatal(err)
			}
			w.drain()
			if during.Load() == 0 || outside.Load() != 0 || s0.m.handingOver(mg) {
				t.Fatalf("during %d, outside %d, still running %t", during.Load(), outside.Load(), s0.m.handingOver(mg))
			}
		})
	}
}

// A hand-over is ended only for an owner that a majority records, at any distance of the epochs.
func TestARetakeEndsNoMarkWithoutAMajorityForTheOwner(t *testing.T) {
	w, s0, _, e := handedOver(t)
	w.net.Lock()
	w.cuts[[2]string{"s0", "s2"}] = true
	w.net.Unlock()
	asked := false
	ok, _ := s0.m.RetakeUnused(context.Background(), mg, e, func(context.Context, string, bool) error { asked = true; return nil })
	if ok || asked || !marked(s0) {
		t.Fatalf("claimed %t, asked %t, mark %t", ok, asked, marked(s0))
	}
	w.drain()
}

// Before the mark goes the primary is made to wait for the lease, the record of the candidate goes with the mark, and a claim that was made already stays as
// it was written.
func TestARetakeLeavesTheWaitMarkerForgetsTheCandidateAndKeepsTheClaim(t *testing.T) {
	ctx := context.Background()
	w, s0, _, e := handedOver(t)
	if err := s0.m.RecordCandidate(mg, "s1"); err != nil {
		t.Fatal(err)
	}
	if err := ClaimEpoch(s0.m.c.Dir, mg, Claim{At: e, Made: s0.m.now()}); err != nil {
		t.Fatal(err)
	}
	before, _ := readClaim(s0.m.c.Dir, mg)
	w.ticks(20)
	waited := false
	s0.m.atStep = func(name string) {
		if name == "retake:markRemoved" {
			waited = markerExists(s0.m.c.Dir, WaitMarker, mg)
		}
	}
	ok, err := s0.m.RetakeUnused(ctx, mg, e, func(context.Context, string, bool) error {
		if err := os.Remove(MarkerPath(s0.m.c.Dir, WaitMarker, mg)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return nil
	})
	if !ok || err != nil || !waited || s0.m.Candidate(mg) != "" {
		t.Fatalf("retake %t %v, wait marker %t, candidate %q", ok, err, waited, s0.m.Candidate(mg))
	}
	if after, have := readClaim(s0.m.c.Dir, mg); !have || !after.Made.Equal(before.Made) {
		t.Fatalf("the claim was written again: %v, was %v", after, before)
	}
	w.drain()
}

// A mark that cannot be read is a mark: it is ended with the full proof and not left behind.
func TestARetakeTreatsAnUnreadableMarkAsAMark(t *testing.T) {
	w, s0, _, e := handedOver(t)
	path := MarkerPath(s0.m.c.Dir, RelinquishedMarker, mg)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	only := true
	ok, err := s0.m.RetakeUnused(context.Background(), mg, e, func(_ context.Context, _ string, onlyOwner bool) error { only = onlyOwner; return nil })
	if !ok || err != nil || only || marked(s0) {
		t.Fatalf("retake %t %v, only the owner %t, mark %t", ok, err, only, marked(s0))
	}
	w.drain()
}

// stopped is a switchover that stopped s0 cleanly, released its lease and ended there: the mark is on s0 and no epoch was taken.
func stopped(t *testing.T) (*world, *mserver, *mserver, int64) {
	t.Helper()
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s0, s1 := w.servers["s0"], w.servers["s1"]
	s0.dir.running = false
	if _, err := s0.m.ReleaseGroup(context.Background(), mg); err != nil {
		t.Fatal(err)
	}
	w.ticks(20)
	if s0.m.Holds(mg) || !marked(s0) {
		t.Fatal("not held by the mark")
	}
	return w, s0, s1, s0.dir.epoch
}

// The candidate took no epoch: the old primary ends the mark itself and runs again under its own epoch. A candidate that wakes up afterwards gets no epoch.
func TestAHandOverWithNoNewerEpochIsEndedByTheOldPrimary(t *testing.T) {
	ctx := context.Background()
	w, s0, s1, e := stopped(t)
	for name, f := range map[string]int64{"another epoch": e + 1, "none": 0} {
		if ok, err := s0.m.EndOwnHandOver(ctx, mg, f); ok || err != nil || !marked(s0) {
			t.Fatalf("%s: %t %v", name, ok, err)
		}
	}
	end := s0.m.HandOver(mg)
	if ok, err := s0.m.EndOwnHandOver(ctx, mg, e); ok || err != nil || !marked(s0) {
		t.Fatalf("during a hand-over: %t %v", ok, err)
	}
	end()
	if ok, err := s0.m.EndOwnHandOver(ctx, mg, e); !ok || err != nil || marked(s0) || s0.m.Relinquished(mg) {
		t.Fatalf("not ended: %t %v", ok, err)
	}
	w.ticks(30)
	if !s0.m.Holds(mg) || s0.dir.epoch != e {
		t.Fatalf("not running again: holds %t epoch %d, %q", s0.m.Holds(mg), s0.dir.epoch, s0.m.HeldReason())
	}
	_ = s1.m.Adopt(mg, AdoptHolder)
	w.ticks(20)
	if _, err := s1.m.TakeEpoch(ctx, mg); err == nil || !s0.m.Holds(mg) {
		t.Fatalf("a late candidate took the epoch from a running primary: %v", err)
	}
	w.drain()
}

// The candidate takes the next epoch before the old primary has its lease back: the mark may still go, and the old primary stays held.
func TestACandidateThatTakesTheEpochFirstKeepsTheOldPrimaryHeld(t *testing.T) {
	ctx := context.Background()
	for _, when := range []string{"before the request", "after the mark went"} {
		t.Run(when, func(t *testing.T) {
			w, s0, s1, e := stopped(t)
			take := func() {
				if err := s1.m.Adopt(mg, AdoptHolder); err != nil {
					t.Fatal(err)
				}
				w.ticks(20)
				if got, err := s1.m.TakeEpoch(ctx, mg); err != nil || got != e+1 {
					t.Fatalf("the candidate's epoch: %d %v", got, err)
				}
			}
			if when == "before the request" {
				take()
				if ok, _ := s0.m.EndOwnHandOver(ctx, mg, e); ok || !marked(s0) {
					t.Fatal("ended under a newer epoch")
				}
			} else {
				if ok, err := s0.m.EndOwnHandOver(ctx, mg, e); !ok || err != nil {
					t.Fatalf("%t %v", ok, err)
				}
				take()
			}
			w.ticks(40)
			if s0.m.Holds(mg) || s0.dir.running {
				t.Fatal("the old primary runs beside the candidate")
			}
			w.drain()
		})
	}
}

// No majority for the old primary's own epoch: the mark stays.
func TestNoMarkIsEndedWithoutAMajorityForTheOwnEpoch(t *testing.T) {
	w, s0, _, e := stopped(t)
	w.net.Lock()
	w.cuts[[2]string{"s0", "s1"}], w.cuts[[2]string{"s0", "s2"}] = true, true
	w.net.Unlock()
	if ok, _ := s0.m.EndOwnHandOver(context.Background(), mg, e); ok || !marked(s0) {
		t.Fatal("ended alone")
	}
	w.drain()
}
