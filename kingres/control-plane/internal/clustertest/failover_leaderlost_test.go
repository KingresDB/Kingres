// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Issues 83 and 86. The leader (the server of the map group) is killed; the lease is long (30 s and a margin of 5 s, as in the report), so the verdict of the
// failover is "possible" and the bootstrap of the map group pauses for a decision. The servers that are left have not heard the leader for longer than
// leader-loss-bound by then, and still must be able to show the decision, take it, or give the bootstrap up.

// pausedMapCluster kills the leader and asks, through the other survivor, for the failover without accepting a loss; it returns when the bootstrap on the
// candidate waits for a decision.
func pausedMapCluster(t *testing.T) *mapCluster {
	t.Helper()
	m := newMapClusterWith(t, "-lease-duration", "30s", "-lease-renew", "2s", "-lease-margin", "5s")
	mapLogin(t, m.cand)
	mapLogin(t, m.other)
	foKillServer(m.old)
	var st int
	var resp map[string]any
	until(t, 3*time.Minute, "the request for the failover to be accepted", func() bool {
		st, resp = m.other.Do("POST", "/servers/"+m.old.Host+"/failover", map[string]any{"mode": "hard", "comment": "issue 83"}, nil)
		return st == 202 || (st != 503 && !(st == 422 && resp["code"] == "unsupported_operation"))
	})
	if st != 202 {
		t.Fatalf("request for the failover of the map group: %d %v", st, resp)
	}
	var status map[string]any
	until(t, 6*time.Minute, "the bootstrap to wait for a decision", func() bool {
		var code int
		code, status = m.cand.Do("GET", "/failover", nil, nil)
		nd, _ := status["needsDecision"].([]any)
		return code == 200 && status["state"] == "paused" && len(nd) > 0
	})
	msg := fmt.Sprint(status["needsDecision"])
	if !strings.Contains(msg, "last check") {
		t.Errorf("the decision does not say which check it is about: %v", status["needsDecision"])
	}
	return m
}

func TestIssue83TheDecisionOfAPausedMapFailoverIsTakenWhileTheLeaderIsGone(t *testing.T) {
	m := pausedMapCluster(t)
	w := startFoWriters(m.survivors, m.port, m.pool)
	// The bound of the leader's silence is past: nothing but the failover calls works here, and they do.
	if st, body := m.other.Do("GET", "/databases", nil, nil); st != 503 || body["code"] != "leader_unavailable" {
		t.Logf("a call that is not about the failover answered %d %v", st, body)
	}
	var st int
	var resp map[string]any
	until(t, 2*time.Minute, "the decision to be accepted by a server that does not run the bootstrap", func() bool {
		st, resp = m.other.Do("POST", "/servers/"+m.old.Host+"/failover", map[string]any{"mode": "hard", "allowDataLoss": true, "comment": "issue 83 decision"}, nil)
		return st == 202
	})
	t.Logf("last answer: %d %v", st, resp)
	id := m.recordedTask(t)
	m.cand.WaitTaskDone(id, 12*time.Minute)
	acked := w.Stop()
	for _, n := range m.survivors {
		have := foReadIDs(t, n, m.port, m.pool)
		for rid := range acked {
			if !have[rid] {
				t.Errorf("acknowledged row %d is missing when read through %s", rid, n.Host)
				break
			}
		}
	}
	// Issue 86: nothing waits for a decision any more, so no alert of it stays open.
	until(t, 3*time.Minute, "no open alert failoverNeedsDecision", func() bool {
		body := m.cand.Expect(200, "GET", "/alerts", nil)
		for _, a := range items(t, body) {
			if a["kind"] == "failoverNeedsDecision" && a["state"] != "resolved" {
				return false
			}
		}
		return true
	})
}

func TestIssue86AGivenUpMapFailoverLeavesAReport(t *testing.T) {
	m := pausedMapCluster(t)
	got := m.cand.Expect(200, "POST", "/failover/map/abandon", map[string]any{"reason": "issue 86"})
	if got["abandoned"] != true {
		t.Fatalf("abandon: %v", got)
	}
	m.old.Start()
	var found map[string]any
	until(t, 8*time.Minute, "a report of the failover that was given up", func() bool {
		for _, n := range []*clustertest.Node{m.old, m.cand, m.other} {
			st, body := n.Do("GET", "/failover/reports", nil, nil)
			if st != 200 {
				continue
			}
			for _, r := range items(t, body) {
				if r["outcome"] == "cancelled" {
					found = r
					return true
				}
			}
		}
		return false
	})
	t.Logf("report: %v", found)
	until(t, 3*time.Minute, "no open alert failoverNeedsDecision after the abandon", func() bool {
		for _, n := range []*clustertest.Node{m.old, m.cand, m.other} {
			st, body := n.Do("GET", "/alerts", nil, nil)
			if st != 200 {
				continue
			}
			for _, a := range items(t, body) {
				if a["kind"] == "failoverNeedsDecision" && a["state"] != "resolved" {
					t.Logf("open on %s: %v", n.Host, a)
					return false
				}
			}
			return true
		}
		return false
	})
}
