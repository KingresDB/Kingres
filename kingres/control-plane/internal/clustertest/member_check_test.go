// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// The calls that reveal a stored secret (POST /secret/fetch, /secret/state) answer a member only. On a server that does not lead the list of members is not at hand (it is in
// the system database that only the leader holds), so the server asks the leader (POST /member/check, 0.3.1). Here a follower asks another follower: a member is answered
// (not refused as not_member), and the same server, once it is no longer a member in the leader's list although its certificate is still valid (a server in the middle of
// its join, or one removed whose revocation has not arrived), is refused by the other follower, by the leader and at once.
func TestSecretReadsAreRefusedToAServerThatIsNoLongerAMember(t *testing.T) {
	c := clustertest.Form(t, 3)
	leader, a, b := c.Nodes[0], c.Nodes[1], c.Nodes[2]
	call := func(from, to *clustertest.Node, path string) int {
		t.Helper()
		st, err := from.InternalCall(to, "POST", path, map[string]any{"id": "ref", "kind": "active"}, nil)
		if err != nil {
			t.Fatalf("node %d -> node %d %s: %v", from.Index, to.Index, path, err)
		}
		return st
	}
	for _, path := range []string{"/secret/fetch", "/secret/state"} {
		if st := call(b, a, path); st == http.StatusForbidden || st == http.StatusServiceUnavailable {
			t.Errorf("a member (node %d) was refused by a follower on %s: %d", b.Index, path, st)
		}
		if st := call(a, leader, path); st == http.StatusForbidden || st == http.StatusServiceUnavailable {
			t.Errorf("a member was refused by the leader on %s: %d", path, st)
		}
	}
	// node b stops being a member in the leader's list, its certificate is still valid
	conn := leader.ServicePG("kingres_system")
	if _, err := conn.Exec(context.Background(), "UPDATE kingres_cp.server SET status = 'pending' WHERE server_id = $1", b.Host); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/secret/fetch", "/secret/state"} {
		if st := call(b, a, path); st != http.StatusForbidden {
			t.Errorf("a server that is no longer a member was answered by a follower on %s: %d, want 403", path, st)
		}
		if st := call(b, leader, path); st != http.StatusForbidden {
			t.Errorf("a server that is no longer a member was answered by the leader on %s: %d, want 403", path, st)
		}
	}
}
