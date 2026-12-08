// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
)

// NodeAnswer is what one node said to GET /replication/topology.
type NodeAnswer struct {
	Node int
	OK   bool
	Body map[string]any
}

func num(m map[string]any, k string) int {
	f, _ := m[k].(float64)
	return int(f)
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func member(m map[string]any, hostNode map[string]int) (Member, bool) {
	if m == nil {
		return Member{}, false
	}
	n, ok := hostNode[str(m, "serverId")]
	if !ok {
		return Member{}, false
	}
	ss := str(m, "syncState")
	st := str(m, "state")
	return Member{InstanceID: num(m, "instanceId"), Node: n, Port: num(m, "port"), Running: st == "running",
		Streaming: st == "running" && (ss == "sync" || ss == "quorum")}, true
}

// BuildSnapshot merges the answers of the nodes into one Snapshot. hostNode
// maps a server id to the index of its node; clusterBody is GET /cluster of
// any node that answered (nil when none did).
//
// A node claims the primary of a group when its own answer says the primary
// runs on it and that it holds the lease (state held): the lease state is the
// answering server's own knowledge, so two claims are two servers that each
// believe they hold it.
func BuildSnapshot(answers []NodeAnswer, clusterBody map[string]any, hostNode map[string]int, hosts []string, durability string) Snapshot {
	s := Snapshot{Total: len(hosts), Durability: durability, Claims: map[int][]int{}, Leader: -1}
	views := map[int]GroupView{}
	var order []int
	for _, a := range answers {
		if !a.OK {
			continue
		}
		s.Reachable++
		gl, _ := a.Body["groups"].([]any)
		for _, x := range gl {
			g, _ := x.(map[string]any)
			if g == nil {
				continue
			}
			id := num(g, "id")
			v := GroupView{ID: id, Answered: a.Node}
			v.IsMap, _ = g["isMapGroup"].(bool)
			pm, _ := g["primary"].(map[string]any)
			if p, ok := member(pm, hostNode); ok {
				v.Primary = &p
			}
			sl, _ := g["standbys"].([]any)
			for _, y := range sl {
				if m, ok := member(y.(map[string]any), hostNode); ok {
					v.Standbys = append(v.Standbys, m)
				}
			}
			lease, _ := g["lease"].(map[string]any)
			v.LeaseHeld = str(lease, "state") == "held"
			if v.LeaseHeld && v.Primary != nil && v.Primary.Node == a.Node {
				s.Claims[id] = append(s.Claims[id], a.Node)
			}
			old, seen := views[id]
			switch {
			case !seen:
				order = append(order, id)
				views[id] = v
			case v.Primary != nil && v.Primary.Node == a.Node && (old.Primary == nil || old.Primary.Node != old.Answered):
				views[id] = v // the view of the node that runs the primary is the best one
			}
		}
	}
	sort.Ints(order)
	for _, id := range order {
		s.Groups = append(s.Groups, views[id])
	}
	if clusterBody != nil {
		if ml, _ := clusterBody["managerLeader"].(map[string]any); ml != nil {
			if n, ok := hostNode[str(ml, "serverId")]; ok {
				s.Leader = n
			}
		}
		if oa, _ := clusterBody["openAlerts"].(map[string]any); oa != nil {
			s.CriticalAlert = num(oa, "critical") > 0
		}
	}
	return s
}

// RestNode is the part of a node that the feed reads (clustertest.Node).
type RestNode interface {
	Do(method, path string, body any, headers map[string]string) (int, map[string]any)
}

// RestFeed is the Feed over the REST API of the nodes and the entry point of
// the first one.
type RestFeed struct {
	Nodes      []RestNode
	Hosts      []string // server id of each node
	Durability string
	Start      time.Time
	// Phase reads the newest row of kingres.bucket_move through a node's
	// entry point; nil means "no move is visible".
	Phase func(ctx context.Context) (string, error)

	once     sync.Once
	hostNode map[string]int
}

func (f *RestFeed) init() {
	f.once.Do(func() {
		f.hostNode = map[string]int{}
		for i, h := range f.Hosts {
			f.hostNode[h] = i
		}
	})
}

func (f *RestFeed) Snapshot(ctx context.Context) (Snapshot, error) {
	f.init()
	answers := make([]NodeAnswer, len(f.Nodes))
	var cluster map[string]any
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i, n := range f.Nodes {
		wg.Add(1)
		go func(i int, n RestNode) {
			defer wg.Done()
			st, body := n.Do("GET", "/replication/topology", nil, nil)
			answers[i] = NodeAnswer{Node: i, OK: st == 200, Body: body}
			if st == 200 {
				mu.Lock()
				have := cluster != nil
				mu.Unlock()
				if !have {
					if cs, cb := n.Do("GET", "/cluster", nil, nil); cs == 200 {
						mu.Lock()
						cluster = cb
						mu.Unlock()
					}
				}
			}
		}(i, n)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	s := BuildSnapshot(answers, cluster, f.hostNode, f.Hosts, f.Durability)
	if s.Reachable == 0 {
		return s, fmt.Errorf("no node answered GET /replication/topology")
	}
	return s, nil
}

func (f *RestFeed) Audit(ctx context.Context) ([]AuditItem, error) {
	for _, n := range f.Nodes {
		st, body := n.Do("GET", "/audit?limit=100", nil, nil)
		if st != 200 {
			continue
		}
		var out []AuditItem
		items, _ := body["items"].([]any)
		for _, x := range items {
			m, _ := x.(map[string]any)
			t, err := time.Parse(time.RFC3339Nano, str(m, "timestamp"))
			if err != nil {
				continue
			}
			it := AuditItem{ID: int64(num(m, "id")), Action: str(m, "action"), At: t}
			if str(m, "resourceType") == "shardGroup" {
				it.Resource = str(m, "resourceId")
			}
			if f, ok := m["id"].(float64); ok {
				it.ID = int64(f)
			}
			out = append(out, it)
		}
		return out, nil
	}
	return nil, fmt.Errorf("no node answered GET /audit")
}

func (f *RestFeed) MovePhase(ctx context.Context) (string, error) {
	if f.Phase == nil {
		return "", nil
	}
	return f.Phase(ctx)
}
