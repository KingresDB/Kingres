// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

// healthCatalog is three servers: the map group (0) with its primary on b and standbys on a and c, and group 1 with its primary on a and standbys on b and c.
func healthCatalog() *catalog {
	cat := &catalog{byNode: map[int32]*serverInfo{}, byServer: map[string]*serverInfo{}, groups: map[int32][]node{}}
	id := int32(0)
	add := func(group int32, host, role string) {
		id++
		sv := cat.byServer[host]
		if sv == nil {
			sv = &serverInfo{ID: host, Host: host}
			cat.byServer[host] = sv
			cat.servers = append(cat.servers, sv)
		}
		n := node{ID: id, Group: group, Host: host, Port: 5432, Role: role, Active: true}
		cat.byNode[id] = sv
		sv.Nodes = append(sv.Nodes, n)
		cat.groups[group] = append(cat.groups[group], n)
	}
	add(0, "b", "primary")
	add(0, "a", "standby")
	add(0, "c", "standby")
	add(1, "a", "primary")
	add(1, "b", "standby")
	add(1, "c", "standby")
	return cat
}

// The issue 126 state: the map group's standby on a is in the catalog and does not stream; the overview must say what the topology says.
func TestOverviewJudgesTheGroupsAsTheTopology(t *testing.T) {
	cat := healthCatalog()
	streaming := func(hosts ...string) []walSender {
		var out []walSender
		for _, h := range hosts {
			out = append(out, walSender{AppName: h, ClientAddr: h, State: "streaming", SyncState: "quorum"})
		}
		return out
	}
	full := map[int32][]walSender{0: streaming("a", "c"), 1: streaming("b", "c")}
	cases := []struct {
		name      string
		senders   map[int32][]walSender
		unread    int32 // group whose primary cannot be read, -1 none
		dead      map[string]bool
		down      map[int32]bool
		under     int
		wantWords []string
	}{
		{name: "all streaming", senders: full, unread: -1},
		{name: "the map group is one standby short", senders: map[int32][]walSender{0: streaming("c"), 1: full[1]}, unread: -1, under: 1,
			wantWords: []string{"shard group 0 (the map group): 1 of 2 standbys are streaming"}},
		{name: "another group is one standby short", senders: map[int32][]walSender{0: full[0], 1: streaming("b")}, unread: -1, under: 1,
			wantWords: []string{"shard group 1: 1 of 2 standbys are streaming"}},
		{name: "a server is down", senders: full, unread: -1, dead: map[string]bool{"c": true}, under: 2,
			wantWords: []string{"shard group 0", "shard group 1"}},
		{name: "the replication state cannot be read", senders: full, unread: 1,
			wantWords: []string{"shard group 1: the replication state cannot be read"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Store{}
			s.readRepl = func(_ context.Context, n node) primaryReading {
				if n.Group == tc.unread {
					return primaryReading{}
				}
				return primaryReading{ok: true, timeline: 1, senders: tc.senders[n.Group]}
			}
			states := s.groupStates(context.Background(), cat, tc.dead, tc.down)
			_, under, degraded := judgeGroups(states, 2)
			if under != tc.under {
				t.Fatalf("under-replicated %d, want %d (%v)", under, tc.under, degraded)
			}
			all := strings.Join(degraded, "\n")
			if len(tc.wantWords) == 0 && all != "" {
				t.Fatalf("degraded: %s", all)
			}
			for _, w := range tc.wantWords {
				if !strings.Contains(all, w) {
					t.Fatalf("%q is not in %q", w, all)
				}
			}
			// The same judgement as the topology of the same reading.
			for _, st := range states {
				sg := buildGroupLive(cat, st.group, s.readRepl(context.Background(), node{Group: st.group}), nil, tc.dead)
				if sg.Health != st.health {
					t.Fatalf("group %d: overview %s, topology %s", st.group, st.health, sg.Health)
				}
			}
		})
	}
}

func TestAStandbyWithoutAConnectionIsNotShownAsRunning(t *testing.T) {
	cat := healthCatalog()
	sg := buildGroupLive(cat, 0, primaryReading{ok: true, senders: []walSender{{ClientAddr: "c", State: "streaming"}}}, nil, nil)
	got := map[string]string{}
	for _, m := range sg.Standbys {
		got[m.ServerID] = m.State
	}
	if got["a"] != "degraded" || got["c"] != "running" || sg.Health != "degraded" {
		t.Fatalf("%v %s", got, sg.Health)
	}
}

func TestHealthReasons(t *testing.T) {
	sum := store.ClusterSummary{MapGroupAvailable: true}
	sum.Servers.Dead = 1
	got := strings.Join(healthReasons(sum, map[int32]bool{0: true}, []string{"x"}), "\n")
	for _, w := range []string{"shard group 0 (the map group): the primary does not accept connections", "x", "1 servers are dead"} {
		if !strings.Contains(got, w) {
			t.Fatalf("%q not in %q", w, got)
		}
	}
	if r := healthReasons(store.ClusterSummary{MapGroupAvailable: true}, nil, nil); len(r) != 0 {
		t.Fatal(r)
	}
}
