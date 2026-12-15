// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"sort"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Issue 91: GET /upgrade asked of a server that is not the manager leader answered the servers it knew itself (only itself). The read is the leader's: every server answers the
// same list of all the servers.
func TestUpgradeStatusAnswersTheWholeClusterOnEveryServer(t *testing.T) {
	c := clustertest.Form(t, 3)
	var want string
	for i, n := range c.Nodes {
		st, body := n.Do("GET", "/upgrade", nil, nil)
		if st != 200 {
			t.Fatalf("GET /upgrade on node %d: %d %v", i, st, body)
		}
		items, _ := body["servers"].([]any)
		var ids []string
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				ids = append(ids, m["serverId"].(string))
			}
		}
		sort.Strings(ids)
		if len(ids) != 3 {
			t.Errorf("node %d lists %d servers: %v", i, len(ids), ids)
		}
		got := strings.Join(ids, ",")
		if i == 0 {
			want = got
		} else if got != want {
			t.Errorf("node %d lists %s, node 0 lists %s", i, got, want)
		}
	}
}
