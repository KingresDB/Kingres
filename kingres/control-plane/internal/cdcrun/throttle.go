// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"time"
)

// throttle keeps the applier under cdc.applyMaxTps source transactions a second: after a group of n transactions it waits until n/tps seconds have passed since the group
// before it was allowed to start. The wait holds the loop, so the reading side runs into the window and the source is read no faster than it is applied. 0 is no limit.
type throttle struct {
	tps  int
	now  func() time.Time
	next time.Time
}

// wait returns the time to wait after a group of n transactions that committed at now, and moves the schedule.
func (t *throttle) wait(n int) time.Duration {
	if t.tps <= 0 || n <= 0 {
		return 0
	}
	now := t.now()
	if t.next.Before(now) {
		t.next = now
	}
	t.next = t.next.Add(time.Duration(float64(n) / float64(t.tps) * float64(time.Second)))
	if d := t.next.Sub(now); d > 0 {
		if d > time.Minute {
			d = time.Minute
		}
		return d
	}
	return 0
}

func (t *throttle) after(ctx context.Context, n int) {
	if d := t.wait(n); d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	}
}
