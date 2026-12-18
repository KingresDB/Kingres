// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// 0.5.1 walkthrough F4: while the server of a group is down and the failover has not promoted a standby, the group has no primary. The servers to audit must then
// be unknown (an error), not a list without that server: the one server that holds a local table would be left out and the others would show the table as missing.
func TestAGroupWithoutAPrimaryMakesTheServersOfTheGuardAuditUnknown(t *testing.T) {
	member := func(id string) *api.ReplicationMember { return &api.ReplicationMember{ServerID: id} }
	topo := api.ReplicationTopology{Groups: []api.ShardGroup{{ID: 1, Primary: member("s1")}, {ID: 2, Primary: member("s2")}}}
	n := &cdcNodes{topology: func(context.Context) (api.ReplicationTopology, error) { return topo, nil }}
	got, err := n.Servers(context.Background(), "d")
	if err != nil || len(got) != 2 || got[0] != "s1" || got[1] != "s2" {
		t.Fatalf("all primaries present: %v %v", got, err)
	}
	topo.Groups[1].Primary = nil
	if got, err := n.Servers(context.Background(), "d"); err == nil {
		t.Fatalf("a group without a primary must make the answer unknown, got %v", got)
	}
}

// The refusal says what to do: the operator repeats after the failover, or removes a group that will not come back (review of 0.5.2, L4).
func TestTheAnswerForAGroupWithoutAPrimaryNamesTheGroupAndTheWayOut(t *testing.T) {
	topo := api.ReplicationTopology{Groups: []api.ShardGroup{{ID: 7}}}
	n := &cdcNodes{topology: func(context.Context) (api.ReplicationTopology, error) { return topo, nil }}
	_, err := n.Servers(context.Background(), "d")
	if err == nil || !strings.Contains(err.Error(), "group 7") || !strings.Contains(err.Error(), "repeat") || !strings.Contains(err.Error(), "remove the group") {
		t.Fatalf("the message must name the group and the way out: %v", err)
	}
}
