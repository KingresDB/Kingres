// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Issue 64: a server that is asked to join a cluster whose first server runs without its internal API (the setting of the packages and of the Docker quick start: no
// internal-listen) is told at once, with the setting to change (503 service_unavailable with Retry-After), and no task is made on either server. Before, the join was
// accepted (202) and the task failed in its second step with a bare "connection refused".
func TestJoinToAServerWithoutItsInternalAPIIsRefusedAtOnce(t *testing.T) {
	c := clustertest.New(t, 2)
	first, second := c.Nodes[0], c.Nodes[1]
	first.Extra = []string{"-internal-listen="}
	first.Start()
	first.InitCluster("no-internal-api")
	second.Start()

	st, body := second.JoinFrom(first, "")
	if st != http.StatusServiceUnavailable || body["code"] != "service_unavailable" {
		t.Fatalf("join-cluster: status %d, %v; want 503 service_unavailable", st, body)
	}
	detail, _ := body["detail"].(string)
	if !strings.Contains(detail, "internal-listen") && !strings.Contains(detail, "KINGRES_INTERNAL_LISTEN") {
		t.Errorf("the answer does not name the setting to change: %q", detail)
	}
	// no task: the first server has none besides its own setup, and the second one has not started any (it is still uninitialized, the token still works)
	if tid := body["taskId"]; tid != nil {
		t.Errorf("the answer names a task: %v", tid)
	}
	for _, it := range items(t, first.Expect(200, "GET", "/tasks?limit=200", nil)) {
		if k, _ := it["kind"].(string); strings.Contains(k, "join") || strings.Contains(k, "add") {
			t.Errorf("a join task exists on the first server: %v", it)
		}
	}
}
