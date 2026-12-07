// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

var hosts = []string{"127.0.0.2", "127.0.0.3", "127.0.0.4"}
var hostNode = map[string]int{"127.0.0.2": 0, "127.0.0.3": 1, "127.0.0.4": 2}

func j(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// what a node that runs group 1's primary answers (it holds the lease) and what the others answer
const topoHome = `{"groups":[
 {"id":0,"isMapGroup":true,"primary":{"serverId":"127.0.0.2","instanceId":1,"port":5001,"state":"running","role":"primary"},"standbys":[],"lease":{"state":"held","holder":"127.0.0.2","enforced":true}},
 {"id":1,"isMapGroup":false,"primary":{"serverId":"127.0.0.2","instanceId":2,"port":5002,"state":"running","role":"primary"},"standbys":[{"serverId":"127.0.0.3","instanceId":102,"port":6002,"state":"running","role":"standby","syncState":"sync"}],"lease":{"state":"held","holder":"127.0.0.2","enforced":true}},
 {"id":2,"isMapGroup":false,"primary":{"serverId":"127.0.0.3","instanceId":3,"port":5003,"state":"running","role":"primary"},"standbys":[{"serverId":"127.0.0.4","instanceId":103,"port":6003,"state":"running","role":"standby","syncState":"async"}],"lease":{"state":"granted","holder":"127.0.0.3","enforced":true}}]}`

func TestBuildSnapshot(t *testing.T) {
	a := j(t, topoHome)
	s := BuildSnapshot([]NodeAnswer{{Node: 0, OK: true, Body: a}, {Node: 1, OK: false}, {Node: 2, OK: true, Body: a}}, j(t,
		`{"managerLeader":{"serverId":"127.0.0.3"},"openAlerts":{"critical":1}}`), hostNode, hosts, "sync")
	if s.Reachable != 2 || s.Total != 3 || s.Leader != 1 || !s.CriticalAlert || s.Durability != "sync" {
		t.Fatalf("%+v", s)
	}
	if len(s.Groups) != 3 || !s.Groups[0].IsMap || s.Groups[1].Primary.Port != 5002 || s.Groups[1].Primary.InstanceID != 2 {
		t.Fatalf("groups %+v", s.Groups)
	}
	if !s.Groups[1].Standbys[0].Streaming || s.Groups[2].Standbys[0].Streaming {
		t.Fatal("sync streams, async does not count")
	}
	// node 0 claims groups 0 and 1 (it runs the primaries and says held); nobody claims group 2 in these answers
	if len(s.Claims[1]) != 1 || s.Claims[1][0] != 0 || len(s.Claims[0]) != 1 || len(s.Claims[2]) != 0 {
		t.Fatalf("claims %v", s.Claims)
	}
}

func TestSplitBrainShowsAsTwoClaims(t *testing.T) {
	home := j(t, topoHome)
	// node 1 also believes it runs group 1's primary and holds the lease
	other := j(t, `{"groups":[{"id":1,"primary":{"serverId":"127.0.0.3","instanceId":102,"port":6002,"state":"running","role":"primary"},"standbys":[],"lease":{"state":"held","holder":"127.0.0.3","enforced":true}}]}`)
	s := BuildSnapshot([]NodeAnswer{{Node: 0, OK: true, Body: home}, {Node: 1, OK: true, Body: other}}, nil, hostNode, hosts, "sync")
	if len(s.Claims[1]) != 2 {
		t.Fatalf("claims %v", s.Claims)
	}
	e := NewEnv(&fakeFeed{snap: s}, EnvConfig{ExpectStandbys: 1})
	e.Poll(context.Background())
	if e.Observe().Stable {
		t.Fatal("two claims are not stable")
	}
}

type fakeRest struct {
	status int
	body   map[string]any
	paths  []string
	mu     sync.Mutex
}

func (f *fakeRest) Do(_, path string, _ any, _ map[string]string) (int, map[string]any) {
	f.mu.Lock()
	f.paths = append(f.paths, path)
	f.mu.Unlock()
	if path == "/cluster" {
		return 200, map[string]any{}
	}
	return f.status, f.body
}

func TestRestFeed(t *testing.T) {
	ok := &fakeRest{status: 200, body: j(t, topoHome)}
	down := &fakeRest{status: 0}
	f := &RestFeed{Nodes: []RestNode{ok, down, ok}, Hosts: hosts, Durability: "sync"}
	s, err := f.Snapshot(context.Background())
	if err != nil || s.Reachable != 2 {
		t.Fatalf("%+v %v", s, err)
	}
	f = &RestFeed{Nodes: []RestNode{down, down, down}, Hosts: hosts}
	if _, err := f.Snapshot(context.Background()); err == nil {
		t.Fatal("no node answers")
	}
}

type auditRest struct{ fakeRest }

func (a *auditRest) Do(m, p string, b any, h map[string]string) (int, map[string]any) {
	if p == "/audit?limit=100" {
		return 200, map[string]any{"items": []any{
			map[string]any{"id": 7.0, "action": "autoFailover", "timestamp": "2026-12-08T10:00:00Z"},
			map[string]any{"id": 8.0, "action": "leaseLost", "timestamp": "2026-12-08T10:00:01.5Z", "resourceType": "shardGroup", "resourceId": "2"},
			map[string]any{"id": 9.0, "action": "login", "timestamp": "bad"}}}
	}
	return 0, nil
}

func TestRestFeedAudit(t *testing.T) {
	f := &RestFeed{Nodes: []RestNode{&fakeRest{}, &auditRest{}}, Hosts: hosts}
	items, err := f.Audit(context.Background())
	if err != nil || len(items) != 2 || items[1].Resource != "2" || items[0].At.After(items[1].At) || items[0].ID != 7 {
		t.Fatalf("%+v %v", items, err)
	}
	if ph, err := f.MovePhase(context.Background()); ph != "" || err != nil {
		t.Fatal("no move reader: no phase")
	}
	_ = time.Now
}
