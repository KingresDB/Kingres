// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdckeeper

import "testing"

func TestObserverAlerts(t *testing.T) {
	kinds := func(o *Observation) map[string]string {
		got := map[string]string{}
		for _, c := range EvaluateAlerts(Snapshot{Mirrors: []MirrorFacts{{ID: 1, Name: "m", State: "streaming", LagSeconds: -1, Observed: o}}}) {
			got[c.Kind] = c.Severity
		}
		return got
	}
	const gib = 1 << 30
	for _, c := range []struct {
		name string
		o    *Observation
		want map[string]string
	}{
		{"not observed", nil, map[string]string{}},
		{"quiet", &Observation{SlotRetainedBytes: gib, MaxRetainedBytes: 20 * gib, HeadroomPercent: 90}, map[string]string{}},
		{"half the cap", &Observation{SlotRetainedBytes: 10 * gib, MaxRetainedBytes: 20 * gib, HeadroomPercent: -1}, map[string]string{AlertSlotBehind: "warning"}},
		{"the cap", &Observation{SlotRetainedBytes: 20 * gib, MaxRetainedBytes: 20 * gib, HeadroomPercent: -1}, map[string]string{AlertSlotBehind: "critical"}},
		{"retention 40 percent", &Observation{SlotRetainedBytes: -1, HeadroomPercent: 40}, map[string]string{AlertRetentionRisk: "warning"}},
		{"retention 10 percent", &Observation{SlotRetainedBytes: -1, HeadroomPercent: 10}, map[string]string{AlertRetentionRisk: "critical"}},
		{"server added", &Observation{SlotRetainedBytes: -1, HeadroomPercent: -1, ConnectionHint: true}, map[string]string{AlertConnectionHint: "info"}},
	} {
		got := kinds(c.o)
		if len(got) != len(c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
			continue
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s: %v, want %v", c.name, got, c.want)
			}
		}
	}
}
