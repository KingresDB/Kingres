// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package rebalance

import (
	"testing"
	"time"
)

// The note of the drain wait is read at most once in 20 seconds, not at every look (review of 0.4.1, L5).
func TestNoteEveryReadsRarely(t *testing.T) {
	var n noteEvery
	calls := 0
	mk := func() string { calls++; return "x" }
	t0 := time.Now()
	for i := 0; i < 10; i++ { // 10 looks, 2 s apart
		n.get(t0.Add(time.Duration(i)*2*time.Second), 20*time.Second, mk)
	}
	if calls != 1 {
		t.Fatalf("%d reads in 20 s, want 1", calls)
	}
	if n.get(t0.Add(21*time.Second), 20*time.Second, mk) != "x" || calls != 2 {
		t.Fatalf("after 20 s: %d reads", calls)
	}
}
