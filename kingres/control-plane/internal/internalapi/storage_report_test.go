// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import "testing"

// The storage report of phase 23 (design section 18): a closed call of the table, leader only, handled by the backend, and a server that is not the leader is refused
// before the backend is asked.
func TestStorageReportIsALeaderOnlyCall(t *testing.T) {
	if p, ok := Calls["POST /storage/report"]; !ok || p != LeaderOnly {
		t.Fatalf("POST /storage/report must be in the table with the policy LeaderOnly: %v %v", p, ok)
	}
	if !handled["POST /storage/report"] {
		t.Fatal("POST /storage/report must be dispatched to the backend")
	}
	if fenceRequired["POST /storage/report"] {
		t.Fatal("the report changes nothing, so it needs no fence")
	}
	e := newEnv(t)
	peerC := cert(t, e.ca, "server2")
	pc := e.client(&peerC)
	st, out, err := e.do(pc, "POST", "/storage/report", Version, map[string]any{"database": "shop"})
	if err != nil || st != 403 || out["error"] != "not_leader" {
		t.Fatalf("a server that is not the leader: %d %v %v", st, out, err)
	}
}
