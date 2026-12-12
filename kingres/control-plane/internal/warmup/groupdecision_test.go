// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import "testing"

// The topology numbers an instance by its catalog node, the server by its own instance number (1 for its primary, 100 and more for a standby it hosts): the give-way
// function finds the instance by server, group and role (found on the 0.4.0 image: a run on three servers with a standby each waited for ever with groupUnavailable).
func TestGroupDecisionFindsAnInstanceByServerGroupAndRole(t *testing.T) {
	zero := int64(0)
	members := []Member{ // the catalog numbers 1 to 6
		{ServerID: "kingres-1", InstanceID: 1, Group: 0, Role: "primary", Running: true},
		{ServerID: "kingres-3", InstanceID: 4, Group: 0, Role: "standby", Running: true, LagBytes: &zero},
		{ServerID: "kingres-3", InstanceID: 2, Group: 1, Role: "primary", Running: true},
		{ServerID: "kingres-2", InstanceID: 5, Group: 1, Role: "standby", Running: true, LagBytes: &zero},
		{ServerID: "kingres-2", InstanceID: 3, Group: 2, Role: "primary", Running: true},
		{ServerID: "kingres-1", InstanceID: 6, Group: 2, Role: "standby", Running: true, LagBytes: &zero},
	}
	for _, tg := range []Target{ // the numbers on the servers
		{ServerID: "kingres-1", InstanceID: 1, Group: 0, Role: "primary"},
		{ServerID: "kingres-2", InstanceID: 1, Group: 2, Role: "primary"},
		{ServerID: "kingres-3", InstanceID: 1, Group: 1, Role: "primary"},
		{ServerID: "kingres-1", InstanceID: 102, Group: 2, Role: "standby"},
		{ServerID: "kingres-2", InstanceID: 101, Group: 1, Role: "standby"},
		{ServerID: "kingres-3", InstanceID: 100, Group: 0, Role: "standby"},
	} {
		if d := groupDecision(members, tg, 1<<20); !d.Proceed {
			t.Errorf("%s instance %d (%s of group %d) waits: %q", tg.ServerID, tg.InstanceID, tg.Role, tg.Group, d.Reason)
		}
	}
	// A server that holds no instance of the group and role is still "not listed".
	if d := groupDecision(members, Target{ServerID: "kingres-1", InstanceID: 1, Group: 1, Role: "primary"}, 1<<20); d.Proceed || d.Reason != ReasonGroupUnavailable {
		t.Errorf("an instance that is not in the topology: %+v", d)
	}
}
