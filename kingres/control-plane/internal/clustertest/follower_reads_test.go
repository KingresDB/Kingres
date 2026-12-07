// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"encoding/json"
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
