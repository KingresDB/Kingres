// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package auth

import (
	"testing"
	"time"
)

// ReleaseSlot refunds the event of its own attempt, not the newest event of the key: a success that runs in parallel with failed attempts does not refund one of them.
func TestReleaseSlotRefundsItsOwnEvent(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(3, time.Minute, func() time.Time { return now })
	slot, ok, _ := l.AllowSlot("k") // the attempt that will succeed
	if !ok {
		t.Fatal("refused")
	}
	now = now.Add(time.Second)
	l.Record("k") // a failed attempt of somebody else, newer than the slot
	now = now.Add(time.Second)
	l.Record("k")
	l.ReleaseSlot("k", slot)
	if ok, _ := l.Allow("k"); !ok { // 2 failed + this one = 3
		t.Fatal("the refund did not free one event")
	}
	if ok, _ := l.Allow("k"); ok {
		t.Fatal("the refund took a failed attempt of another client instead of its own event")
	}
	l.ReleaseSlot("k", time.Unix(5, 0)) // an unknown slot changes nothing
}
