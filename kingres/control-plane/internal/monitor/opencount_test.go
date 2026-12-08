// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package monitor_test

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
)

// TallyOpen counts per severity and nothing else.
func TestTallyOpenCountsPerSeverity(t *testing.T) {
	got := monitor.TallyOpen([]api.Alert{{Severity: "critical"}, {Severity: "warning"}, {Severity: "critical"}, {Severity: "info"}, {Severity: "unknown"}})
	if got.Critical != 2 || got.Warning != 1 || got.Info != 1 || got.Partial || got.MissingServers != nil {
		t.Fatalf("%+v", got)
	}
	if z := monitor.TallyOpen(nil); z.Critical+z.Warning+z.Info != 0 {
		t.Fatalf("%+v", z)
	}
}

// The alerts of the local store (ADR 0065) that are open are counted, those that were acknowledged or resolved are not: the set that
// CountOpen tallies is the one ListAfter gives for state "open", which takes the local store through the same listing used here.
func TestOpenCountFollowsTheLocalStoreStates(t *testing.T) {
	l, _ := openLocal(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	ev := map[string]bool{"diskSpaceLow": true, "memoryPressure": true, "clockDifference": true}
	conds := []monitor.Condition{cond("diskSpaceLow", "critical", "server:h1"), cond("memoryPressure", "warning", "server:h1"), cond("clockDifference", "info", "server:h1")}
	if err := l.Reconcile("server:h1", conds, ev, t0); err != nil {
		t.Fatal(err)
	}
	monitor.SetLocal(l)
	t.Cleanup(func() { monitor.SetLocal(nil) })
	open := func() api.OpenAlerts { return monitor.TallyOpen(l.Alerts("open", "", nil, 1000, 7)) }
	if got := open(); got.Critical != 1 || got.Warning != 1 || got.Info != 1 {
		t.Fatalf("three open: %+v", got)
	}
	// Acknowledge the warning: no longer open.
	for _, a := range l.Alerts("open", "warning", nil, 10, 7) {
		if _, err := l.Acknowledge(a.ID, "alice", t0.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if got := open(); got.Critical != 1 || got.Warning != 0 || got.Info != 1 {
		t.Fatalf("acknowledged is not open: %+v", got)
	}
	// The disk recovers: resolved, no longer open.
	if err := l.Reconcile("server:h1", conds[1:], map[string]bool{"diskSpaceLow": true}, t0.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := open(); got.Critical != 0 || got.Info != 1 {
		t.Fatalf("resolved is not open: %+v", got)
	}
}
