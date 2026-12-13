// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"testing"
	"time"
)

// Review rev25mir H4 and M1: cdc.runnerMaxRestarts is enforced over an hour.
func TestRestartLimiterCountsAnHour(t *testing.T) {
	var l restartLimiter
	t0 := time.Now()
	for i := 0; i < 3; i++ {
		if l.failed(t0.Add(time.Duration(i)*time.Minute), 3) {
			t.Fatalf("failure %d is within the limit", i+1)
		}
	}
	if !l.failed(t0.Add(4*time.Minute), 3) {
		t.Fatal("the fourth failure in an hour exceeds a limit of three")
	}
	// the old ones fall out of the window
	if l.failed(t0.Add(3*time.Hour), 3) {
		t.Fatal("a failure after the window starts a new count")
	}
}
