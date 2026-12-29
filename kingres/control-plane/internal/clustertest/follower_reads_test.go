// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Reads of rows that exist only in the system database of the manager leader are answered by the leader whichever server the client asks (the operations are in
// leaderBoundReads). Found on Kubernetes, where a Service spreads the calls over the pods: getNetworkAccess, getPreloadLibraries and listLedgerClientKeys answered 503 on the
// followers. The two reads of the extensions of a database are listed too, because they were suspected of the same fault; they must answer alike on every server as well.
func TestLeaderBoundReadsAnswerAlikeOnEveryServer(t *testing.T) {
	c := clustertest.Form(t, 3)
	body := c.Nodes[0].Expect(202, "POST", "/databases", map[string]any{"name": "app", "ledger": map[string]any{"mode": "optIn"}})
	c.Nodes[0].WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	paths := []struct {
		path   string
		wantOK bool
	}{
		{"/settings/network-access", true},
		{"/cluster/preload", true},
		{"/databases/app/ledger/client-keys", true},
		{"/databases/app/extensions", true},
		{"/databases/app/extensions/catalogue", true},
	}
	for _, p := range paths {
		st0, body0 := c.Nodes[0].Do("GET", p.path, nil, nil)
		if p.wantOK && st0 != 200 {
			t.Fatalf("GET %s on node 0: %d %v", p.path, st0, body0)
		}
		delete(body0, "requestId")
		want, _ := json.Marshal(body0)
		for _, n := range c.Nodes[1:] {
			st, body := n.Do("GET", p.path, nil, nil)
			delete(body, "requestId") // differs on every call
			got, _ := json.Marshal(body)
			if st != st0 || string(got) != string(want) {
				t.Errorf("GET %s: node 0 answers %d %s, node %d answers %d %s", p.path, st0, want, n.Index, st, got)
			}
		}
	}
}

// The summary of a healthy cluster reads the same on every server: a follower answers with the leader's, so the leader has to accept the forwarded read (found on the
// released 0.6.0: every follower said degraded, "the manager leader did not answer").
func TestClusterSummaryAnswersAlikeOnEveryServer(t *testing.T) {
	c := clustertest.Form(t, 3)
	summary := func(i int) []byte {
		st, body := c.Nodes[i].Do("GET", "/cluster/summary", nil, nil)
		if st != 200 {
			t.Fatalf("GET /cluster/summary on node %d: %d %v", i, st, body)
		}
		delete(body, "requestId")
		b, _ := json.Marshal(body)
		return b
	}
	var diff string
	for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(2 * time.Second) {
		want := summary(0)
		diff = ""
		for _, n := range c.Nodes[1:] {
			if got := summary(n.Index); !bytes.Equal(got, want) || bytes.Contains(got, []byte("did not answer")) {
				diff = fmt.Sprintf("node 0 answers %s, node %d answers %s", want, n.Index, got)
			}
		}
		if diff == "" {
			return
		}
	}
	t.Error(diff)
}
