// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// readinessOf asks for the readiness of the change a task recorded.
func readinessOf(t *testing.T, n *clustertest.Node, taskID any) map[string]any {
	t.Helper()
	return n.Expect(200, "GET", fmt.Sprintf("/config/readiness?taskId=%v", taskID), nil)
}

func serverResult(r map[string]any, server string) string {
	for _, s := range anyList(r["servers"]) {
		if m := s.(map[string]any); m["serverId"] == server {
			return fmt.Sprint(m["result"])
		}
	}
	return ""
}

// Issue 117 (ADR 0088), on a cluster of three servers: a change becomes ready on every server; a server that is down makes it unknown and never ready; it is ready once the
// server has caught up; a later change of the same value supersedes the earlier one, which is never ready afterwards.
func TestConfigReadinessAcrossServers(t *testing.T) {
	c := sharedCluster(t)
	leader, n2 := c.Nodes[0], c.Nodes[2]
	// Without a selector, and for a change that does not exist.
	leader.Expect(400, "GET", "/config/readiness", nil)
	leader.Expect(404, "GET", "/config/readiness?changeId=999999999", nil)

	n2.Stop()
	restarted := false
	t.Cleanup(func() {
		if !restarted {
			n2.Start()
			n2.Login(clustertest.AdminUser, clustertest.AdminPass)
		}
	})
	body := leader.Expect(202, "POST", "/config/changes", map[string]any{"changes": []any{cfgChange("work_mem", "cluster", "", "13MB")}})
	id := clustertest.TaskID(body)
	if done := leader.WaitTask(id, 3*time.Minute); done["state"] != "done" {
		t.Fatalf("the task with a server down: %v %v", done["state"], done["error"])
	}
	// The task is done and a server is down: the change is not ready, and the answer says why.
	var r map[string]any
	until(t, 30*time.Second, "the readiness to name the server that is down", func() bool {
		r = readinessOf(t, leader, id)
		return serverResult(r, n2.Host) == "unknown"
	})
	if r["result"] != "unknown" {
		t.Fatalf("with a server down the result is %v, want unknown: %v", r["result"], r)
	}
	if os, _ := r["outstanding"].([]any); len(os) == 0 {
		t.Errorf("no outstanding server: %v", r)
	}
	cov, _ := r["coverage"].(map[string]any)
	if cov["freshConnections"] != "assessed" || cov["existingSessions"] != "followReload" {
		t.Errorf("coverage %v", cov)
	}
	// The servers that answered are effective, and a check narrowed to them is ready.
	narrow := fmt.Sprintf("/config/readiness?taskId=%v&serverIds=%s,%s", id, leader.Host, c.Nodes[1].Host)
	until(t, 60*time.Second, "the two servers that are up to be ready", func() bool { return leader.Expect(200, "GET", narrow, nil)["result"] == "ready" })
	// A server id that is not in the cluster is refused.
	leader.Expect(422, "GET", fmt.Sprintf("/config/readiness?taskId=%v&serverIds=nowhere", id), nil)

	n2.Start()
	restarted = true
	if !n2.Login(clustertest.AdminUser, clustertest.AdminPass) {
		t.Fatal("login after the restart")
	}
	until(t, 4*time.Minute, "the change to be ready on every server after the server returned", func() bool {
		r = readinessOf(t, leader, id)
		return r["result"] == "ready"
	})
	first := r["changes"].([]any)[0].(map[string]any)

	// A later change of the same value supersedes the first one: it is never ready again, and it names the later change.
	body = leader.Expect(202, "POST", "/config/changes", map[string]any{"changes": []any{cfgChange("work_mem", "cluster", "", "14MB")}})
	id2 := clustertest.TaskID(body)
	if done := leader.WaitTask(id2, 3*time.Minute); done["state"] != "done" {
		t.Fatalf("second change: %v %v", done["state"], done["error"])
	}
	r = leader.Expect(200, "GET", fmt.Sprintf("/config/readiness?changeId=%d", int64(first["changeId"].(float64))), nil)
	if r["result"] != "superseded" || r["changes"].([]any)[0].(map[string]any)["supersededBy"] == nil {
		t.Errorf("the first change after a later one: %v", r)
	}
	until(t, 2*time.Minute, "the second change to be ready", func() bool { return readinessOf(t, leader, id2)["result"] == "ready" })
	cfgApplyDone(t, leader, cfgChange("work_mem", "cluster", "", nil))
}
