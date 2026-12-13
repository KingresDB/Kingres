// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"testing"
	"time"
)

// Issue 81: GET /replication/topology says, for every group, what the server that runs its primary enforces, and names that server, whichever
// server answers. Two of the three servers enforce, one does not, so a view that mixed up "my own groups" with "enforced" would show it.
func TestTopologyReportsTheEnforcementOfThePrimarysServerOnEveryServer(t *testing.T) {
	c, groups := leaseCluster(t, false)
	enforcing := map[int]bool{0: true, 2: true}
	for i, n := range c.Nodes {
		n.ForceEnforce = enforcing[i]
		n.Heal()
	}
	for answering, n := range c.Nodes {
		for i, g := range groups {
			want := enforcing[i]
			deadline := time.Now().Add(time.Minute)
			for {
				l, _ := replicationGroup(t, n, g)["lease"].(map[string]any)
				got := l != nil && l["enforced"] == want && l["enforcedBy"] == c.Nodes[i].Host
				if got {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("server %d, group %d: lease %v, want enforced=%v by %s", answering, g, l, want, c.Nodes[i].Host)
				}
				time.Sleep(500 * time.Millisecond)
			}
		}
	}
	// A server that cannot be reached leaves the answer unknown, never a guess.
	victim := c.Nodes[1]
	victim.Isolate()
	defer victim.Heal()
	deadline := time.Now().Add(time.Minute)
	for {
		l, _ := replicationGroup(t, c.Nodes[0], groups[1])["lease"].(map[string]any)
		if l != nil && l["enforcedBy"] == nil && l["enforced"] == false {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("with the primary's server cut off the lease is %v, want enforcedBy null", l)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
