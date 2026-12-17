// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// TestSwitchoverTimeAndCleanRejoin measures a planned switchover of a group between two healthy servers and checks what the console walkthrough of
// 0.5.1 found wrong: the switchover took far longer than its plan said (134 s of stopped writes against ten), and the old primary, which was stopped
// cleanly, was rebuilt by pg_rewind. It logs the plan's estimate and the time of every event of the report, and fails when the task or the pause of the
// writes takes longer than the plan said, when a step ran into a wait that only a failover has (the synchronous list of the new primary), or when the old
// primary is not brought back as a standby by a plain start (method "clean") but by pg_rewind or a base backup. The cluster has the lease settings of a
// deployment (the defaults).
func TestSwitchoverTimeAndCleanRejoin(t *testing.T) { switchoverTimeAndCleanRejoin(t, 1) }

// TestSwitchoverTimeAndCleanRejoinTwoReplicas is the same with two standbys per group: the third server follows the new primary too, and its standby
// must stay what it was (the walkthrough had two replicas, and the new primary had marked that standby as one that had lost its slot).
func TestSwitchoverTimeAndCleanRejoinTwoReplicas(t *testing.T) { switchoverTimeAndCleanRejoin(t, 2) }

func switchoverTimeAndCleanRejoin(t *testing.T, replicas int) {
	e := swClusterTimed(t, replicas)
	leader, g, old, nw, w := e.leader, e.g, e.old, e.nw, e.w
	plan := leader.Expect(200, "POST", "/servers/"+old.Host+"/failover", map[string]any{"mode": "graceful", "dryRun": true, "shardGroupIds": []int{g},
		"targets": []map[string]any{{"shardGroupId": g, "serverId": nw.Host}}})
	var estimate, pauseEst float64
	if gs, _ := plan["groups"].([]any); len(gs) == 1 {
		gp, _ := gs[0].(map[string]any)
		estimate, _ = gp["estimatedSeconds"].(float64)
		pauseEst, _ = gp["writesPausedSeconds"].(float64)
	}
	t.Logf("TIMING plan: estimatedSeconds=%v writesPausedSeconds=%v", estimate, pauseEst)
	start := time.Now()
	id := swRequest(t, leader, old, nw, g)
	swWait(t, e, id, 8*time.Minute)
	total := time.Since(start)
	t.Logf("TIMING task: %.1f s end to end", total.Seconds())
	var t0 time.Time
	pauseMs := -1.0
	for _, ev := range foEvents(t, leader, id) {
		at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(ev["at"]))
		if t0.IsZero() {
			t0 = at
		}
		t.Logf("TIMING +%6.1f s  %-30v %-22v %v", at.Sub(t0).Seconds(), ev["step"], ev["kind"], ev["message"])
		switch ev["kind"] {
		case "syncNamesPending":
			t.Errorf("the new primary did not name its standbys within the bound of the step: %v", ev)
		case "writesResumed":
			var d struct {
				PauseMs float64 `json:"pauseMs"`
			}
			if msg, _ := ev["message"].(string); json.Unmarshal([]byte(msg), &d) == nil {
				pauseMs = d.PauseMs
			}
		}
	}
	t.Logf("TIMING the writes of the group were stopped for %.1f s", pauseMs/1000)
	if pauseMs < 0 {
		t.Errorf("the report has no event writesResumed with the pause of the writes")
	}
	until(t, 8*time.Minute, "the old primary to be a ready standby of the group", func() bool {
		for _, s := range topology(t, leader)[g] {
			if s.server == old.Host && s.state != "" && s.state != "rebuilding" {
				return true
			}
		}
		return false
	})
	// The report of the group names the way the old primary came back once its rebuild is done.
	var method any
	var op map[string]any
	until(t, 3*time.Minute, "the report to name the way the old primary came back", func() bool {
		rep := leader.Expect(200, "GET", fmt.Sprintf("/failover/reports/%v", id), nil)
		groups, _ := rep["groups"].([]any)
		if len(groups) != 1 {
			return false
		}
		gr, _ := groups[0].(map[string]any)
		op, _ = gr["oldPrimary"].(map[string]any)
		method = op["method"]
		return method != nil
	})
	t.Logf("TIMING old primary: %v", op)
	w.Stop()
	if estimate > 0 && total.Seconds() > estimate {
		t.Errorf("the switchover took %.0f s, the plan said %.0f s", total.Seconds(), estimate)
	}
	if pauseEst > 0 && pauseMs > pauseEst*1000 {
		t.Errorf("the writes were stopped for %.1f s, the plan said %.0f s", pauseMs/1000, pauseEst)
	}
	if method != "clean" {
		t.Errorf("the cleanly stopped old primary came back by %v, want clean (a plain start, no pg_rewind)", method)
	}
}

// swClusterTimed is swCluster with the lease settings a deployment has (the defaults), so that the waits that depend on them show, and with the
// given number of standbys per group.
func swClusterTimed(t *testing.T, replicas int) swEnv {
	t.Helper()
	c, port, pool := foClusterWith(t)
	if replicas > 1 {
		setReplicas(t, c.Leader(), replicas)
		waitStandbysFor(t, c, replicas, 10*time.Minute)
	}
	leader := c.Leader()
	g, old, nw := foVictim(t, c)
	waitFacts(t, leader, g)
	w := startFoWriters(c.Nodes, port, pool)
	until(t, time.Minute, "rows acknowledged before the switchover", func() bool { return w.count() > 40 })
	return swEnv{c, port, pool, leader, g, old, nw, w}
}
