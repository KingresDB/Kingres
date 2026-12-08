// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
)

// Issue 66 (contract 0.53.0). WRITTEN, NOT RUN: it needs WSL and runs in the heavy lane.
//
// The open alert counts of GET /cluster and GET /cluster/summary span all servers: a follower whose monitor finds a fault (its data disk reads 96
// percent full, the fault hook of ADR 0065) raises a critical alert in its own store, and the leader's overview counts it. The counts are those of
// the list GET /alerts?state=open (the same set), the answer is complete, and after the fault goes the alert is no longer counted.
func TestClusterOverviewCountsTheOpenAlertsOfEveryServer(t *testing.T) {
	c := sharedCluster(t)
	leader, f1 := c.Nodes[0], c.Nodes[1]
	t.Cleanup(func() { f1.Heal() })
	f1.Heal()

	// What the list says is open, per severity: the overview must say the same.
	listed := func() map[string]int {
		out := map[string]int{}
		for _, a := range items(t, leader.Expect(200, "GET", "/alerts?state=open&limit=200", nil)) {
			out[a["severity"].(string)]++
		}
		return out
	}
	overview := func(n interface {
		Expect(int, string, string, any) map[string]any
	}) (counts map[string]int, partial bool) {
		oa, _ := n.Expect(200, "GET", "/cluster", nil)["openAlerts"].(map[string]any)
		counts = map[string]int{"critical": int(oa["critical"].(float64)), "warning": int(oa["warning"].(float64)), "info": int(oa["info"].(float64))}
		partial, _ = oa["partial"].(bool)
		return counts, partial
	}
	same := func(a, b map[string]int) bool {
		for _, k := range []string{"critical", "warning", "info"} {
			if a[k] != b[k] {
				return false
			}
		}
		return true
	}

	// A stale alert of an earlier fault of this follower must be gone before the baseline is taken, or the wait below returns at once.
	hasAlert := func(kind string) bool {
		for _, a := range items(t, leader.Expect(200, "GET", "/alerts?state=open&limit=200", nil)) {
			if a["kind"] == kind && a["serverId"] == f1.Host {
				return true
			}
		}
		return false
	}
	until(t, 2*time.Minute, "no open diskSpaceLow of the follower left from an earlier test", func() bool { return !hasAlert("diskSpaceLow") })

	f1.SetFaults(fault.Spec{MonitorDiskUsedPercent: 96})
	until(t, 2*time.Minute, "the alert diskSpaceLow of the follower in the list", func() bool { return hasAlert("diskSpaceLow") })
	if listed()["critical"] < 1 {
		t.Fatalf("the list holds no critical alert although diskSpaceLow is open: %v", listed())
	}
	// The fault's own alert is asserted above; other alerts may come and go meanwhile, so the counts are only compared with the list of the same moment.
	// Every server answers the same, complete counts, equal to the list.
	for _, n := range c.Nodes {
		until(t, time.Minute, "the overview of "+n.Host+" to count the alert", func() bool {
			got, partial := overview(n)
			return !partial && same(got, listed())
		})
	}
	// The summary (a statistics-level read) is the sum.
	sum := leader.Expect(200, "GET", "/cluster/summary", nil)
	want := listed()
	if int(sum["openAlerts"].(float64)) != want["critical"]+want["warning"]+want["info"] || sum["openAlertsPartial"] != nil {
		t.Errorf("summary %v, list %v", sum, want)
	}

	// The fault goes: the alert is resolved and no longer counted.
	f1.Heal()
	until(t, 2*time.Minute, "the overview to stop counting the alert", func() bool {
		got, partial := overview(leader)
		return !partial && !hasAlert("diskSpaceLow") && same(got, listed())
	})
}
