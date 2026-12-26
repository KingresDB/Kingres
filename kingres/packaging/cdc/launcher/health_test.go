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

// A runner that fails after 10 to 59 s (a JVM start plus a connect that fails) counts: this was the review's M1 (it was counted as one failure each time).
func TestFailuresBetweenTenAndSixtySecondsAreCounted(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	h := newHealth(c.now)
	boom := errors.New("exit status 1")
	for i := 1; i <= 4; i++ {
		h.ended(30*time.Second, boom)
		if n, last, at := h.snapshot(); n != i || last != "exit status 1" || at.IsZero() {
			t.Fatalf("after %d failures: %d %q %v", i, n, last, at)
		}
	}
}

// A clean end (a source test, a finished preflight) says nothing about a runner that fails.
func TestACleanEndOfAnotherRunnerDoesNotClearTheCount(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	h := newHealth(c.now)
	boom := errors.New("exit status 1")
	h.ended(5*time.Second, boom)
	h.ended(5*time.Second, nil)
	h.ended(5*time.Second, boom)
	h.ended(2*time.Second, nil)
	if n, _, _ := h.snapshot(); n != 2 {
		t.Fatalf("count %d, want 2", n)
	}
}

func TestARunnerThatLivedAMinuteClearsTheCount(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	h := newHealth(c.now)
	boom := errors.New("exit status 1")
	h.ended(time.Second, boom)
	h.ended(time.Second, boom)
	h.ended(2*time.Minute, nil)
	if n, _, _ := h.snapshot(); n != 0 {
		t.Fatalf("count %d after a runner that lived two minutes", n)
	}
	h.ended(2*time.Minute, boom) // it lived long: not a failed run in the count, but how it ended is still shown
	if n, last, _ := h.snapshot(); n != 0 || last != "exit status 1" {
		t.Fatalf("count %d last %q", n, last)
	}
}

// The count stops saying "failing" when no runner has failed for the window (a paused mirror no longer retries).
func TestAnOldFailureNoLongerCounts(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	h := newHealth(c.now)
	boom := errors.New("exit status 1")
	for i := 0; i < 3; i++ {
		h.ended(time.Second, boom)
	}
	c.t = c.t.Add(failureWindow + time.Second)
	if n, _, _ := h.snapshot(); n != 0 {
		t.Fatalf("count %d after the window", n)
	}
}
