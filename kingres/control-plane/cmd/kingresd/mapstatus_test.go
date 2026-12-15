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

// Review of issue 83: GET /failover on a server that does not run the bootstrap of the map group asks the candidate while the old leader is not heard.
func TestFailoverStatusOnANonCandidateAsksTheCandidate(t *testing.T) {
	ctx := context.Background()
	m, _ := abandonRig(t) // self s2, no bootstrap here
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
	// The old leader is heard: nothing is asked, the request goes on to the leader.
	asked = ""
	m.liveOf = func(context.Context, string) string { return "live" }
	if _, ok := m.RemoteStatus(ctx); ok || asked != "" {
		t.Fatalf("asked %q ok %v while the old leader is heard", asked, ok)
	}
	// This server is the candidate: its own Status answers, nothing is asked.
	m.liveOf = func(context.Context, string) string { return "dead" }
	m.candidateOf = func(context.Context) (string, error) { return "s2", nil }
	if _, ok := m.RemoteStatus(ctx); ok || asked != "" {
		t.Fatalf("the candidate asked itself: %q %v", asked, ok)
	}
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
