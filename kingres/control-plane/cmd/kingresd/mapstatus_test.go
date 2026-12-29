// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
)

// Review of issue 83: GET /failover on a server that does not run the bootstrap of the map group asks the server that does.
func TestFailoverStatusOnANonCandidateAsksTheCandidate(t *testing.T) {
	ctx := context.Background()
	m, _ := abandonRig(t) // self s2, no bootstrap here
	m.memberList = func(context.Context) ([]string, error) { return []string{"s1", "s2", "s3"}, nil }
	m.oldLeaderOf = func(context.Context) (string, error) { return "s1", nil }
	m.candidateOf = func(context.Context) (string, error) { return "s3", nil }
	m.liveOf = func(context.Context, string) string { return "dead" }
	reason := "could lose data"
	var asked string
	m.callPeer = func(_ context.Context, server, method, path string, _, out any) error {
		asked = server + " " + method + " " + path
		b, _ := json.Marshal(mapStatusAnswer{Found: true, Status: failover.Status{State: "paused", PausedReason: &reason}})
		return json.Unmarshal(b, out)
	}
	st, ok := m.RemoteStatus(ctx)
	if !ok || st.State != "paused" || st.PausedReason == nil || *st.PausedReason != reason || asked != "s3 GET /failover/map/status" {
		t.Fatalf("%+v %v %q", st, ok, asked)
	}
	// The old leader is heard (back and held, say): only a bootstrap that waits for a decision is answered.
	m.liveOf = func(context.Context, string) string { return "live" }
	if st, ok := m.RemoteStatus(ctx); !ok || st.State != "paused" {
		t.Fatalf("a paused bootstrap was not answered while the old leader is heard: %+v %v", st, ok)
	}
	m.callPeer = func(_ context.Context, _, _, _ string, _, out any) error {
		b, _ := json.Marshal(mapStatusAnswer{Found: true, Status: failover.Status{State: "running"}})
		return json.Unmarshal(b, out)
	}
	if st, ok := m.RemoteStatus(ctx); ok {
		t.Fatalf("a running bootstrap was answered while the old leader is heard: %+v", st)
	}
	// The candidate has none, another server has one (two servers were asked to fail the group over): it is found.
	m.liveOf = func(context.Context, string) string { return "dead" }
	m.memberList = func(context.Context) ([]string, error) { return []string{"s1", "s2", "s3", "s4"}, nil }
	m.liveOf = func(_ context.Context, s string) string {
		if s == "s1" {
			return "dead"
		}
		return "live"
	}
	m.callPeer = func(_ context.Context, server, _, _ string, _, out any) error {
		b, _ := json.Marshal(mapStatusAnswer{Found: server == "s4", Status: failover.Status{State: "paused"}})
		return json.Unmarshal(b, out)
	}
	if st, ok := m.RemoteStatus(ctx); !ok || st.State != "paused" {
		t.Fatalf("the bootstrap of another server was not found: %+v %v", st, ok)
	}
	m.liveOf = func(context.Context, string) string { return "dead" }
	// A 0.5.0 candidate does not know the call, and one that has no bootstrap answers found=false: the request goes on as before.
	m.candidateOf = func(context.Context) (string, error) { return "s3", nil }
	m.callPeer = func(context.Context, string, string, string, any, any) error {
		return &failover.CallError{Status: 404, Code: "not_found", Message: "no such call"}
	}
	if _, ok := m.RemoteStatus(ctx); ok {
		t.Fatal("a 404 of an older candidate gave a status")
	}
	m.callPeer = func(_ context.Context, _, _, _ string, _, out any) error {
		b, _ := json.Marshal(mapStatusAnswer{})
		return json.Unmarshal(b, out)
	}
	if _, ok := m.RemoteStatus(ctx); ok {
		t.Fatal("found=false gave a status")
	}
	m.candidateOf = func(context.Context) (string, error) { return "", errors.New("no standby") }
	if _, ok := m.RemoteStatus(ctx); ok {
		t.Fatal("no candidate gave a status")
	}
}
