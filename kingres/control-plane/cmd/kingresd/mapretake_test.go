// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

// epochHeldRig is a server whose primary of the map group has no hand-over marker and waits for a newer epoch.
func epochHeldRig(t *testing.T, answers map[string]any) (*resolveRig, *bool) {
	r := newResolveRig(t, answers)
	held := true
	r.m.heldBack = func() bool { return false }
	r.m.epochHeld = func() bool { return held }
	return r, &held
}

// The claim that followed the end of a hold was voided and nothing else asks again: the held server does, with growing waits, until the group is its own.
func TestAnEpochHeldMapPrimaryAsksAgain(t *testing.T) {
	ctx := context.Background()
	in := mapBootstrapStatus{Standby: "in_recovery"}
	r, held := epochHeldRig(t, map[string]any{"s2": in, "s3": in})
	now := time.Unix(1000, 0)
	r.m.watchOnce(ctx, now)
	if r.endedNow() != 1 {
		t.Fatal("not asked")
	}
	r.m.watchOnce(ctx, now.Add(heldBackEvery/2))
	if r.endedNow() != 1 {
		t.Fatal("asked again before its wait")
	}
	r.m.watchOnce(ctx, now.Add(heldBackEvery))
	r.m.watchOnce(ctx, now.Add(2*heldBackEvery))
	if r.endedNow() != 2 {
		t.Fatalf("the wait did not grow: %d", r.endedNow())
	}
	r.m.watchOnce(ctx, now.Add(3*heldBackEvery))
	if r.endedNow() != 3 {
		t.Fatalf("not asked after the longer wait: %d", r.endedNow())
	}
	for i := range 20 {
		r.m.watchOnce(ctx, now.Add(time.Hour+time.Duration(i)*retakeMostWait))
	}
	if r.m.retakeWait != retakeMostWait {
		t.Fatalf("the longest wait: %v", r.m.retakeWait)
	}
	*held = false
	r.m.watchOnce(ctx, now.Add(2*time.Hour))
	if r.m.retakeWait != 0 || r.endedNow() != 23 {
		t.Fatalf("a primary that is not held is left alone: %v %d", r.m.retakeWait, r.endedNow())
	}
}

// The same proof as for a hold with its marker, and every server has to answer: an owner that promoted, a silent server and an active bootstrap keep the hold.
func TestAnEpochHeldMapPrimaryStaysHeld(t *testing.T) {
	ctx := context.Background()
	in := mapBootstrapStatus{Standby: "in_recovery"}
	for name, answers := range map[string]map[string]any{
		"promoted":   {"s2": mapBootstrapStatus{Standby: "primary"}, "s3": in},
		"unknown":    {"s2": mapBootstrapStatus{Standby: "unknown"}, "s3": in},
		"silent":     {"s2": in, "s3": errors.New("down")},
		"bootstrap":  {"s2": mapBootstrapStatus{Active: true, Standby: "in_recovery"}, "s3": in},
		"no standby": {"s2": mapBootstrapStatus{Standby: "none"}, "s3": mapBootstrapStatus{Standby: "none"}},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := epochHeldRig(t, answers)
			r.cand = "s2" // a record that is left over does not narrow who has to answer
			r.m.watchOnce(ctx, time.Unix(1000, 0))
			if r.endedNow() != 0 {
				t.Fatal("asked for the group")
			}
		})
	}
	r, _ := epochHeldRig(t, map[string]any{"s2": in, "s3": in})
	if _, err := r.m.journal.Begin("b1", "s1", 3, "manual", "alice", false); err != nil {
		t.Fatal(err)
	}
	r.m.watchOnce(ctx, time.Unix(1000, 0))
	if r.endedNow() != 0 {
		t.Fatal("asked for the group during an own bootstrap")
	}
}

// A give-up whose client is gone finishes: the lease is let go of and the answer is that of a finished call.
func TestAGiveUpOutlivesItsClient(t *testing.T) {
	m, js := abandonRig(t)
	released := false
	m.releaseFence = func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		released = true
		return nil
	}
	if _, err := js.Begin("b1", "s1", 3, "manual", "alice", false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ans, err := m.abandonLocalFull(ctx, "test")
	if err != nil || !ans.Abandoned || !released {
		t.Fatalf("%+v %v released %v", ans, err, released)
	}
}
