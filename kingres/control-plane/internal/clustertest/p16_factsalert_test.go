// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package clustertest_test

import (
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// factsAlert returns the alert serverFactsUnreadable that is in the given state for the server (nil when there is none), and the kinds of the package
// alerts of any other server in that state (they must stay empty here: only the stopped server is unreadable).
func factsAlert(t *testing.T, n *clustertest.Node, state, server string) (found map[string]any, others []string) {
	t.Helper()
	// While a server is gone the node that is asked can be busy with its own lease or its instance: the call is repeated for up to three minutes.
	var body map[string]any
	for end := time.Now().Add(3 * time.Minute); ; time.Sleep(2 * time.Second) {
		var st int
		if st, body = n.Do("GET", "/alerts?state="+state+"&limit=200", nil, nil); st == 200 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("GET /alerts on node %d answers %d for three minutes: %v\n%s", n.Index, st, body, n.LogTail(3000))
		}
	}
	for _, a := range items(t, body) {
		if a["kind"] != "serverFactsUnreadable" {
			continue
		}
		if a["serverId"] == server {
			found = a
		} else {
			others = append(others, a["serverId"].(string))
		}
	}
	return found, others
}

// TestServerFactsUnreadableAlert (phase 16, the alert for an unreadable peer): one server of three is stopped; the leader cannot read its facts. Nothing is
// raised before the bound of ten minutes of checks in a row, the alert (warning, subject server:<id>) is open after it, and it is cleared at the first check
// that reads the server again. The scheduler interval is 3 s, so the job of the packages checks every 15 s.
//
// Takes about 14 minutes. The stopped server is a follower: the check is a job of the manager leader, and a change of leader would start the count again.
func TestServerFactsUnreadableAlert(t *testing.T) {
	if testing.Short() {
		t.Skip("takes about 14 minutes")
	}
	c := clustertest.FormWithExtra(t, 3, []string{"-partition-scheduler-interval", "3s"}, nil)
	leader, down := c.Nodes[0], c.Nodes[2]

	// Healthy first: no alert of this kind.
	if a, o := factsAlert(t, leader, "open", down.Host); a != nil || len(o) != 0 {
		t.Fatalf("an alert before anything was stopped: %v %v", a, o)
	}

	down.Stop()
	t.Cleanup(func() {
		if !down.Running() {
			down.Start()
		}
	})
	stopped := time.Now()

	// Before the bound: no alert, checked once at about five minutes.
	time.Sleep(5 * time.Minute)
	if a, _ := factsAlert(t, leader, "open", down.Host); a != nil {
		t.Fatalf("the alert is open %v after the stop, before the bound of ten minutes: %v", time.Since(stopped), a)
	}

	// After the bound: open, as a warning for the stopped server only.
	var a map[string]any
	waitFor(t, c, "the alert serverFactsUnreadable for the stopped server", 8*time.Minute, func() bool {
		var others []string
		a, others = factsAlert(t, leader, "open", down.Host)
		if len(others) != 0 {
			t.Fatalf("the alert is open for a server that is running: %v", others)
		}
		return a != nil
	})
	if age := time.Since(stopped); age < 9*time.Minute+30*time.Second {
		t.Errorf("the alert was raised %v after the stop; the bound is ten minutes of checks", age)
	}
	if a["severity"] != "warning" {
		t.Errorf("severity %v, want warning", a["severity"])
	}
	if msg, _ := a["message"].(string); !strings.Contains(msg, down.Host) {
		t.Errorf("the message does not name the server %s: %q", down.Host, msg)
	}
	// One alert for the server, not one per check.
	n := 0
	_, openBody := leader.Do("GET", "/alerts?state=open&limit=200", nil, nil)
	for _, x := range items(t, openBody) {
		if x["kind"] == "serverFactsUnreadable" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d open alerts of the kind, want 1", n)
	}

	// The server comes back: the next check that reads it clears the alert.
	down.Start()
	if !down.Login(clustertest.AdminUser, clustertest.AdminPass) {
		t.Fatalf("cannot sign in on the restarted server\n%s", down.LogTail(2000))
	}
	waitFor(t, c, "the alert to clear after the server is back", 4*time.Minute, func() bool {
		open, _ := factsAlert(t, leader, "open", down.Host)
		return open == nil
	})
	if cleared, _ := factsAlert(t, leader, "resolved", down.Host); cleared == nil {
		t.Errorf("the alert is not open any more but is not listed as resolved either")
	}
}
