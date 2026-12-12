// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import "testing"

func TestObserve(t *testing.T) {
	o, lag := Observe(SlotState{Exists: true, RestartLSN: 100, ConfirmedFlush: 400, Current: 1000}, 5000, true)
	if o.SlotRetainedBytes != 900 || lag != 600 || o.MaxRetainedBytes != 5000 || !o.ConnectionHint || o.HeadroomPercent >= 0 {
		t.Errorf("%+v %d", o, lag)
	}
	if o, lag := Observe(SlotState{}, 5000, false); o.SlotRetainedBytes != -1 || lag != -1 {
		t.Errorf("no slot: %+v %d", o, lag)
	}
	if o, _ := Observe(SlotState{Exists: true, WALStatus: "lost", RestartLSN: 1, Current: 2}, 5000, false); o.SlotRetainedBytes != 5000 {
		t.Errorf("lost slot: %+v", o)
	}
	if !(SlotState{}).Lost() || !(SlotState{Exists: true, WALStatus: "lost"}).Lost() || (SlotState{Exists: true, WALStatus: "reserved"}).Lost() {
		t.Error("Lost")
	}
}
