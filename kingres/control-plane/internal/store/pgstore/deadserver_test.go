// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

// A catalog keeps the role of a primary until a failover has changed it. With a server dead, the group of its primary is unavailable and its standbys do not
// count as copies (C02: the overview said 0 unavailable buckets and the topology said the primary was running).
func deadServerCatalog() *catalog {
	nodes := []node{
		{ID: 1, Group: 0, Host: "a", Port: 5432, Role: "primary", Active: true},
		{ID: 2, Group: 1, Host: "b", Port: 5432, Role: "primary", Active: true},
		{ID: 3, Group: 1, Host: "a", Port: 5433, Role: "standby", Active: true},
		{ID: 4, Group: 2, Host: "c", Port: 5432, Role: "primary", Active: true},
		{ID: 5, Group: 2, Host: "b", Port: 5433, Role: "standby", Active: true},
	}
	c := &catalog{nodes: nodes, groups: map[int32][]node{}, byNode: map[int32]*serverInfo{}}
	servers := map[string]*serverInfo{}
	for _, n := range nodes {
		c.groups[n.Group] = append(c.groups[n.Group], n)
		if servers[n.Host] == nil {
			servers[n.Host] = &serverInfo{ID: n.Host, Host: n.Host, Active: true}
		}
		c.byNode[n.ID] = servers[n.Host]
	}
	return c
}

func TestGroupHealthLiveCountsADeadServer(t *testing.T) {
	cat := deadServerCatalog()
	if un, under := groupHealthLive(cat, 2, 1, nil); un || under {
		t.Fatalf("all servers alive: unavailable=%v under=%v", un, under)
	}
	dead := map[string]bool{"c": true}
	if un, _ := groupHealthLive(cat, 2, 1, dead); !un {
		t.Error("the primary of group 2 is on a dead server: the group must be unavailable")
	}
	if un, _ := groupHealthLive(cat, 1, 1, dead); un {
		t.Error("group 1 has a live primary")
	}
	// the standby of group 1 is on server a: with a dead, the group is below its copies
	if un, under := groupHealthLive(cat, 1, 1, map[string]bool{"a": true}); un || !under {
		t.Errorf("a standby on a dead server is not a copy: unavailable=%v under=%v", un, under)
	}
}

func TestTopologyDoesNotCallThePrimaryOfADeadServerRunning(t *testing.T) {
	cat := deadServerCatalog()
	g := buildGroupLive(cat, 2, primaryReading{ok: true}, nil, map[string]bool{"c": true})
	if g.Primary == nil || g.Primary.State == "running" {
		t.Fatalf("primary state = %+v, want not running", g.Primary)
	}
	if g.Health != "unavailable" {
		t.Errorf("health = %q, want unavailable", g.Health)
	}
	g = buildGroupLive(cat, 1, primaryReading{ok: true}, nil, map[string]bool{"a": true})
	if g.Health != "degraded" || g.Standbys[0].State == "running" {
		t.Errorf("a standby on a dead server: health %q, standby %+v", g.Health, g.Standbys[0])
	}
}

func TestClusterHealthSeesGroupsBelowTheReplicaCountAndUnknownBuckets(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*store.ClusterSummary)
		want string
	}{
		{"all well", func(*store.ClusterSummary) {}, "healthy"},
		{"standbys failed to form, no bucket in the groups (F041-H)", func(s *store.ClusterSummary) { s.UnderReplicatedGroups = 2 }, "degraded"},
		{"buckets of an unasked primary", func(s *store.ClusterSummary) { s.Buckets.Unknown = 5 }, "degraded"},
		{"buckets on a dead server", func(s *store.ClusterSummary) { s.Buckets.Unavailable = 5 }, "critical"},
	}
	for _, c := range cases {
		sum := store.ClusterSummary{MapGroupAvailable: true}
		c.mut(&sum)
		if got := clusterHealth(sum, 0); got != c.want {
			t.Errorf("%s: health %q, want %q", c.name, got, c.want)
		}
	}
}
