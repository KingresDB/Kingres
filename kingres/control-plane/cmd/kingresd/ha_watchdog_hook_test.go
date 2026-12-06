// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The hook of a start acts only for a primary with a known group (0.3.1, review M2): a standby, and an instance whose group is unknown, start no watchdog.
func TestTheStartHookActsOnlyForAPrimaryOfAKnownGroup(t *testing.T) {
	cases := []struct {
		name    string
		group   int32
		primary bool
		want    int32
	}{
		{"a primary of a group", 3, true, 1},
		{"a standby", 3, false, 0},
		{"a primary of an unknown group", instance.GroupUnknown, true, 0},
		{"a standby of an unknown group", instance.GroupUnknown, false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var started atomic.Int32
			h := watchdogAfterStart(func(int) (int32, bool) { return c.group, c.primary },
				func(g int32) {
					if g != c.group {
						t.Errorf("started for group %d, want %d", g, c.group)
					}
					started.Add(1)
				},
				func(int32) bool { return true }, time.Millisecond, 50*time.Millisecond)
			h(1)
			time.Sleep(20 * time.Millisecond)
			if started.Load() != c.want {
				t.Fatalf("start calls = %d, want %d", started.Load(), c.want)
			}
		})
	}
}

// L1: the watchdog that ended with the instance may still hold its lock when the hook runs; the hook asks again until one runs, and stops when it does, and
// stops at its limit when none ever does.
func TestTheStartHookAsksAgainUntilAWatchdogRuns(t *testing.T) {
	var starts, polls atomic.Int32
	h := watchdogAfterStart(func(int) (int32, bool) { return 1, true },
		func(int32) { starts.Add(1) },
		func(int32) bool { return polls.Add(1) > 4 }, // not running for the first polls, as while the old one ends
		2*time.Millisecond, time.Second)
	h(1)
	time.Sleep(200 * time.Millisecond)
	if n := starts.Load(); n < 2 || n > 5 {
		t.Fatalf("start calls = %d, want the first and then one per poll until a watchdog ran (2 to 5)", n)
	}
	after := starts.Load()
	time.Sleep(50 * time.Millisecond)
	if starts.Load() != after {
		t.Fatal("the hook went on asking after a watchdog ran")
	}

	var never atomic.Int32
	h = watchdogAfterStart(func(int) (int32, bool) { return 1, true },
		func(int32) { never.Add(1) }, func(int32) bool { return false }, 2*time.Millisecond, 40*time.Millisecond)
	h(1)
	time.Sleep(200 * time.Millisecond)
	stopped := never.Load()
	if stopped < 2 {
		t.Fatalf("start calls = %d: the hook did not ask again", stopped)
	}
	time.Sleep(60 * time.Millisecond)
	if never.Load() != stopped {
		t.Fatal("the hook did not stop at its limit")
	}
}
