// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
)

// The cluster proof of ADR 0061: a failover that paused only because a node could not be reached is repeated by the manager leader. The fault point
// "promote:nodeconnect" makes kingres.promote_node fail on the leader as a node that cannot be connected to (the outage of the name service of the kind test);
// the step "Make the catalog follow" waits for WaitBound (2 minutes), tries again after handing the lease over, and pauses.

const transientPrefix = "[repeated automatically] "

var retryAuditRe = regexp.MustCompile(`"retry":(\d+|"ended")`)

// retryAudits returns the audit lines of the repetitions (autoFailover with a "retry" detail) of the leader, one per event.
func retryAudits(t *testing.T, n *clustertest.Node) []string {
	t.Helper()
	var out []string
	for _, ln := range strings.Split(auditActions(t, n), "\n") {
		if strings.Contains(ln, `"autoFailover"`) && retryAuditRe.MatchString(ln) {
			out = append(out, ln)
		}
	}
	return out
}

// failoverBlockedAlerts returns the messages of the open alerts of kind failoverBlocked.
func failoverBlockedAlerts(n *clustertest.Node) []string {
	_, body := n.Do("GET", "/alerts?limit=200", nil, nil)
	var out []string
	items, _ := body["items"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		if m["kind"] == "failoverBlocked" && m["state"] != "resolved" {
			msg, _ := m["message"].(string)
			out = append(out, msg)
		}
	}
	return out
}

func startPauseRetryFailover(t *testing.T, spec func(g int) fault.Spec) (c *clustertest.Cluster, leader, old *clustertest.Node, id any) {
	t.Helper()
	c, _, _ = foClusterWith(t, "-lease-duration", "12s", "-lease-renew", "2s", "-lease-margin", "3s")
	leader = c.Leader()
	g, old, _ := foVictim(t, c)
	waitFacts(t, leader, g)
	foKillServer(old)
	leader.SetFaults(spec(g))
	st, resp := leader.DoThroughRestart("POST", "/servers/"+old.Host+"/failover", map[string]any{"mode": "hard"}, nil)
	if st != 202 {
		t.Fatalf("failover request: %d %v", st, resp)
	}
	return c, leader, old, clustertest.TaskID(resp)
}

func nodeConnectFault(int) fault.Spec {
	return fault.Spec{FailoverPoint: "promote:nodeconnect", FailoverMode: "connect"}
}

// Run 1: the connection fault is held past WaitBound and past two repetitions, then lifted. No request of an operator is made after the first one.
func TestPausedFailoverIsRepeatedByTheLeaderUntilTheConnectionWorks(t *testing.T) {
	start := time.Now()
	_, leader, _, id := startPauseRetryFailover(t, nodeConnectFault)
	task := foWaitTask(t, leader, id, 10*time.Minute, "done", "failed", "paused")
	if task["state"] != "paused" {
		t.Fatalf("the task did not pause: %v", task)
	}
	t.Logf("+%s first pause: detail=%v", time.Since(start).Round(time.Second), task["detail"])
	if d, _ := task["detail"].(string); !strings.HasPrefix(d, transientPrefix) {
		t.Fatalf("the detail of the pause lacks the prefix %q: %v", transientPrefix, task)
	}
	if a := failoverBlockedAlerts(leader); len(a) == 0 {
		t.Fatalf("no failoverBlocked alert while the task is paused")
	}
	// The leader repeats it: wait for two audit events (each repetition runs the step against the fault for about four minutes and pauses again).
	until(t, 15*time.Minute, "two repetitions in the audit log", func() bool { return len(retryAudits(t, leader)) >= 2 })
	t.Logf("+%s two repetitions seen; audit lines: %d", time.Since(start).Round(time.Second), len(retryAudits(t, leader)))
	st, mid := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
	t.Logf("task during the second repetition: %d state=%v detail=%v", st, mid["state"], mid["detail"])
	leader.Heal()
	healed := time.Now()
	task = foWaitTask(t, leader, id, 12*time.Minute, "done", "failed")
	if task["state"] != "done" {
		t.Fatalf("the task did not end done after the fault was lifted: %v", task)
	}
	t.Logf("+%s done, %s after the fault was lifted (no operator request)", time.Since(start).Round(time.Second), time.Since(healed).Round(time.Second))
	audits := retryAudits(t, leader)
	log := leader.LogTail(8000000)
	logged := strings.Count(log, `"msg":"failover paused task: repeated the step"`)
	t.Logf("repetition audit events: %d, log lines 'repeating the step': %d", len(audits), logged)
	for _, a := range audits {
		t.Logf("audit: %s", a)
		if !strings.Contains(a, `"resourceType":"server"`) {
			t.Errorf("the audit event does not have the resource type server: %s", a)
		}
	}
	if len(audits) < 2 || len(audits) != logged {
		t.Errorf("one autoFailover audit event per repetition expected: %d events, %d repetitions logged", len(audits), logged)
	}
	for _, a := range audits {
		if strings.Contains(a, `"ended"`) {
			t.Errorf("the repetitions ended in a run that should have succeeded: %s", a)
		}
	}
	waitAlert(t, leader, "failoverBlocked", false, 2*time.Minute)
	if a := failoverBlockedAlerts(leader); len(a) != 0 {
		t.Errorf("failoverBlocked is not cleared: %v", a)
	}
	// Nothing was left paused and the exclusion is lifted: a database can be created again.
	leader.Expect(202, "POST", "/databases", map[string]any{"name": "fo2", "sharding": map[string]any{"enabled": true, "bucketCount": 16}})
}

// Control: an ordinary pause (injected at a step, a pause that needs a decision) is never repeated.
func TestOrdinaryFailoverPauseIsNotRepeated(t *testing.T) {
	start := time.Now()
	_, leader, old, id := startPauseRetryFailover(t, func(g int) fault.Spec {
		return fault.Spec{FailoverPoint: fmt.Sprintf("Group %d: %s:before", g, failover.StepCatalog), FailoverMode: "pause"}
	})
	task := foWaitTask(t, leader, id, 8*time.Minute, "done", "failed", "paused")
	if task["state"] != "paused" {
		t.Fatalf("the task did not pause: %v", task)
	}
	d, _ := task["detail"].(string)
	t.Logf("+%s paused: %v", time.Since(start).Round(time.Second), d)
	if strings.HasPrefix(d, transientPrefix) {
		t.Fatalf("an ordinary pause carries the prefix: %v", task)
	}
	// Longer than the first delay (30 s) and several turns of the loop (10 s).
	time.Sleep(3 * time.Minute)
	_, again := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
	if again["state"] != "paused" {
		t.Fatalf("the ordinary pause was resumed by itself: %v", again)
	}
	if a := retryAudits(t, leader); len(a) != 0 {
		t.Fatalf("a repetition was audited for an ordinary pause: %v", a)
	}
	if n := strings.Count(leader.LogTail(8000000), `"msg":"failover paused task: repeated the step"`); n != 0 {
		t.Fatalf("the loop logged %d repetitions of an ordinary pause", n)
	}
	leader.Heal()
	st, resp := leader.DoThroughRestart("POST", "/servers/"+old.Host+"/failover", map[string]any{"mode": "hard", "allowDataLoss": true}, nil)
	if st != 202 && st != 200 {
		t.Fatalf("the repeated request: %d %v", st, resp)
	}
	foWaitTask(t, leader, id, 8*time.Minute, "done")
}

// Run 2 (about 40 minutes, the real bounds; set KINGRES_TEST_HAPAUSE_LONG=1): the fault is held until the repetitions end. The detail of the task and the alert say
// so, the alert stays open while the task is paused, and the repeated request of an operator finishes the task once the fault is lifted.
func TestPausedFailoverRepetitionsEndAndTheOperatorFinishesIt(t *testing.T) {
	if os.Getenv("KINGRES_TEST_HAPAUSE_LONG") == "" {
		t.Skip("set KINGRES_TEST_HAPAUSE_LONG=1: the run holds the fault for more than the 30 minutes of the bound")
	}
	start := time.Now()
	_, leader, old, id := startPauseRetryFailover(t, nodeConnectFault)
	until(t, 50*time.Minute, "the end of the repetitions in the audit log", func() bool {
		for _, a := range retryAudits(t, leader) {
			if strings.Contains(a, `"ended"`) {
				return true
			}
		}
		return false
	})
	ended := time.Now()
	audits := retryAudits(t, leader)
	t.Logf("+%s the repetitions ended; %d audit events (%d repetitions)", time.Since(start).Round(time.Second), len(audits), len(audits)-1)
	for _, a := range audits {
		t.Logf("audit: %s", a)
		if !strings.Contains(a, `"resourceType":"server"`) || !strings.Contains(a, fmt.Sprintf(`"resourceId":"%s"`, old.Host)) {
			t.Errorf("the audit event does not name the server %s: %s", old.Host, a)
		}
	}
	task := foWaitTask(t, leader, id, 10*time.Minute, "done", "failed", "paused")
	if task["state"] != "paused" {
		t.Fatalf("expected paused after the repetitions ended: %v", task)
	}
	d, _ := task["detail"].(string)
	t.Logf("detail after the end: %v", d)
	if !strings.HasPrefix(d, "[automatic repetitions ended]") {
		t.Errorf("the detail of the task after the give-up lacks the prefix: %v", d)
	}
	// The alert says so and stays open for the next minutes while the task is paused (a few loop turns of 10 s each).
	var msgs []string
	until(t, 2*time.Minute, "the alert to say the repetitions ended", func() bool {
		msgs = failoverBlockedAlerts(leader)
		for _, m := range msgs {
			if strings.Contains(m, "automatic repetitions ended") {
				return true
			}
		}
		return false
	})
	t.Logf("+%s after the give-up the alert is open: %v", time.Since(ended).Round(time.Second), msgs)
	n := len(retryAudits(t, leader))
	for time.Since(ended) < 4*time.Minute {
		time.Sleep(15 * time.Second)
		open := false
		for _, m := range failoverBlockedAlerts(leader) {
			if strings.Contains(m, "automatic repetitions ended") {
				open = true
			}
		}
		if !open {
			t.Fatalf("the alert of the give-up was closed %s after it while the task is paused", time.Since(ended).Round(time.Second))
		}
		_, cur := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
		if cur["state"] != "paused" {
			t.Fatalf("the task left paused by itself after the give-up: %v", cur)
		}
	}
	if m := len(retryAudits(t, leader)); m != n {
		t.Errorf("a repetition ran after the end: %d -> %d", n, m)
	}
	t.Logf("+%s the alert is still open and the task still paused", time.Since(ended).Round(time.Second))
	leader.Heal()
	st, resp := leader.DoThroughRestart("POST", "/servers/"+old.Host+"/failover", map[string]any{"mode": "hard"}, nil)
	if st != 202 && st != 200 {
		t.Fatalf("the repeated request: %d %v", st, resp)
	}
	foWaitTask(t, leader, id, 12*time.Minute, "done")
	t.Logf("+%s the operator's request finished the task", time.Since(start).Round(time.Second))
	waitAlert(t, leader, "failoverBlocked", false, 2*time.Minute)
	if a := failoverBlockedAlerts(leader); len(a) != 0 {
		t.Errorf("failoverBlocked is not cleared after the task is done: %v", a)
	}
}
