// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"errors"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func TestBackoffGrowsAndIsCapped(t *testing.T) {
	want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60, 60}
	for i, w := range want {
		if got := backoff(i + 1); got != w*time.Second {
			t.Errorf("backoff(%d) = %v, want %v", i+1, got, w*time.Second)
		}
	}
	if backoff(1000) != backoffCeiling {
		t.Error("not capped for a large count")
	}
}

func TestQuickFailuresRefuseNewRunnersForGrowingTime(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	h := newHealth(c.now)
	if ok, _ := h.allow(); !ok {
		t.Fatal("a fresh launcher refuses a runner")
	}
	boom := errors.New("signal: killed")
	h.ended(time.Second, boom)
	if ok, d := h.allow(); ok || d != time.Second {
		t.Fatalf("after one failure: allow=%v wait=%v", ok, d)
	}
	c.t = c.t.Add(time.Second)
	if ok, _ := h.allow(); !ok {
		t.Fatal("still refused after the wait")
	}
	h.ended(time.Second, boom)
	if ok, d := h.allow(); ok || d != 2*time.Second {
		t.Fatalf("after two failures: allow=%v wait=%v", ok, d)
	}
	if n, last, at := h.snapshot(); n != 2 || last != "signal: killed" || at.IsZero() {
		t.Fatalf("snapshot %d %q %v", n, last, at)
	}
}

func TestLongLifeAndCleanEndClearTheCount(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	h := newHealth(c.now)
	boom := errors.New("exit status 1")
	h.ended(time.Second, boom)
	h.ended(time.Second, boom)
	h.ended(2*time.Minute, boom)
	if n, _, _ := h.snapshot(); n != 0 {
		t.Fatalf("count %d after a runner that lived two minutes", n)
	}
	h.ended(time.Second, boom)
	h.ended(time.Second, nil)
	if n, _, _ := h.snapshot(); n != 0 {
		t.Fatalf("count %d after a clean end", n)
	}
	if ok, _ := h.allow(); !ok {
		t.Fatal("a clean end leaves a wait")
	}
}

func TestSlowFailureIsOneFailureWithTheShortestWait(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	h := newHealth(c.now)
	boom := errors.New("exit status 137")
	h.ended(time.Second, boom)
	h.ended(time.Second, boom)
	h.ended(30*time.Second, boom)
	if n, _, _ := h.snapshot(); n != 1 {
		t.Fatalf("count %d, want 1", n)
	}
	if _, d := h.allow(); d != time.Second {
		t.Fatalf("wait %v", d)
	}
}
