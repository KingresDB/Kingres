// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"testing"
	"time"
)

func TestTheApplierIsHeldUnderMaxTps(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	th := &throttle{tps: 100, now: func() time.Time { return now }}
	if d := th.wait(50); d != 500*time.Millisecond {
		t.Fatalf("50 transactions at 100 a second wait half a second, got %v", d)
	}
	// the next group comes after 200 ms: the schedule is 300 ms ahead and the new group adds its own time
	now = now.Add(200 * time.Millisecond)
	if d := th.wait(50); d != 800*time.Millisecond {
		t.Fatalf("got %v", d)
	}
	now = now.Add(time.Hour)
	if d := th.wait(10); d != 100*time.Millisecond {
		t.Fatalf("an idle mirror starts afresh: %v", d)
	}
	if (&throttle{now: time.Now}).wait(1000) != 0 {
		t.Error("0 is no limit")
	}
}
