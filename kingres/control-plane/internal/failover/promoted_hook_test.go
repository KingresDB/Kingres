// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The hook after the promotion (phase 8, atomic visibility, not released) gets the group, the new primary and what the failover proved: a switchover and a hard
// failover whose verdict is "none" prove completeness; a hard failover that could lose data does not. A failing hook never fails the failover.
func TestPromotedHookTellsWhatWasProved(t *testing.T) {
	for _, tc := range []struct {
		name   string
		world  func() *world
		in     Input
		proved bool
	}{
		{"hard failover with a synchronous standby (verdict none)", newWorld, hardInput(), true},
		{"hard failover of a group that ran without a synchronous standby", func() *world {
			w := newWorld()
			w.facts.SyncStreaming = false
			return w
		}, Input{Mode: ModeHard, ServerID: "s1", Groups: []int32{1}, Trigger: "manual", RequestedBy: "tester", AllowDataLoss: true}, false},
		{"switchover", gracefulWorld, gracefulInput(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := tc.world()
			r := w.runner()
			w.fakeClock(r)
			var got []Promoted
			r.OnPromoted = func(_ context.Context, p Promoted) error { got = append(got, p); return nil }
			if name, err := runAll(t, r, tc.in); err != nil {
				t.Fatalf("%s: %v\n%s", name, err, strings.Join(w.log, "\n"))
			}
			if len(got) != 1 || got[0].Group != 1 || got[0].Server != "s2" || got[0].ProvedComplete != tc.proved {
				t.Fatalf("hook calls: %+v (proved want %t)", got, tc.proved)
			}
		})
	}
}

func TestPromotedHookErrorDoesNotFailTheFailover(t *testing.T) {
	w := newWorld()
	r := w.runner()
	w.fakeClock(r)
	calls := 0
	r.OnPromoted = func(context.Context, Promoted) error { calls++; return errors.New("the hook failed") }
	if name, err := runAll(t, r, hardInput()); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if calls != 1 || w.rows.outcome != "completed" {
		t.Fatalf("calls %d, outcome %q", calls, w.rows.outcome)
	}
}

// A failover without the hook runs as before.
func TestNoHookIsHarmless(t *testing.T) {
	w := newWorld()
	r := w.runner()
	w.fakeClock(r)
	if r.OnPromoted != nil {
		t.Fatal("the runner of the tests has a hook")
	}
	if name, err := runAll(t, r, hardInput()); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// The step before the promotion (phase 8): called once, before the promotion, when completeness cannot be proved (a hard failover whose verdict is not none);
// skipped for a switchover and for the verdict none; an error of it does not stop the promotion.
func TestBeforePromoteRunsBeforeThePromotionWhenCompletenessIsNotProved(t *testing.T) {
	asyncWorld := func() *world {
		w := newWorld()
		w.facts.SyncStreaming = false
		return w
	}
	hardLoss := Input{Mode: ModeHard, ServerID: "s1", Groups: []int32{1}, Trigger: "manual", RequestedBy: "tester", AllowDataLoss: true}
	for _, tc := range []struct {
		name  string
		world func() *world
		in    Input
		calls int
		fail  bool
	}{
		{"hard failover that could lose data", asyncWorld, hardLoss, 1, false},
		{"the hook fails: the promotion goes on", asyncWorld, hardLoss, 1, true},
		{"verdict none", newWorld, hardInput(), 0, false},
		{"switchover", gracefulWorld, gracefulInput(), 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := tc.world()
			r := w.runner()
			w.fakeClock(r)
			var got []Promoted
			r.BeforePromote = func(_ context.Context, p Promoted) error {
				got = append(got, p)
				w.log = append(w.log, "before-promote")
				if tc.fail {
					return errors.New("the store is stopped")
				}
				return nil
			}
			if name, err := runAll(t, r, tc.in); err != nil {
				t.Fatalf("%s: %v\n%s", name, err, strings.Join(w.log, "\n"))
			}
			if len(got) != tc.calls {
				t.Fatalf("the hook was called %d times, want %d", len(got), tc.calls)
			}
			if tc.calls == 1 {
				if got[0].Group != 1 || got[0].Server != "s2" || got[0].ProvedComplete {
					t.Fatalf("%+v", got[0])
				}
				mustOrder(t, w, "before-promote", "promote s2")
			}
			if w.index("promote s2") < 0 {
				t.Fatal("the standby was not promoted")
			}
		})
	}
}
