// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
)

func standby(server, state string, sync *string, lag *int64) api.ReplicationMember {
	return api.ReplicationMember{ServerID: server, Role: "standby", State: state, SyncState: sync, LagBytes: lag}
}

func TestFailoverReadinessOf(t *testing.T) {
	g := api.ShardGroup{ID: 3}
	gid := int32(3)
	for _, tc := range []struct {
		name     string
		rd       failover.Readiness
		running  bool
		possible bool
		cand     string
		verdict  string
		blockers []string
	}{
		{"possible with a synchronous candidate", failover.Readiness{Possible: true, Candidate: "s2", Verdict: "none"}, false, true, "s2", "none", nil},
		{"possible, with a loss", failover.Readiness{Possible: true, Candidate: "s2", Verdict: "possible"}, false, true, "s2", "possible", nil},
		{"a blocker of the preflight", failover.Readiness{Candidate: "s2", Verdict: "none", Blockers: []failover.Blocker{{Code: "rebalance_in_progress", ShardGroupID: &gid}}}, false, false, "s2", "none", []string{"rebalance_in_progress"}},
		{"possible is not said with a blocker", failover.Readiness{Possible: true, Candidate: "s2", Verdict: "none", Blockers: []failover.Blocker{{Code: "quorum_unavailable"}}}, false, false, "s2", "none", []string{"quorum_unavailable"}},
		{"no candidate", failover.Readiness{Blockers: []failover.Blocker{{Code: "no_replica_available"}}}, false, false, "", "", []string{"no_replica_available"}},
		{"a failover runs", failover.Readiness{Possible: true, Candidate: "s2", Verdict: "none"}, true, false, "", "", []string{"failover_in_progress"}},
	} {
		r := failoverReadinessOf(g, tc.rd, tc.running, api.Time{})
		if r.Possible != tc.possible {
			t.Errorf("%s: possible = %v", tc.name, r.Possible)
		}
		if (tc.cand == "") != (r.CandidateServerID == nil) || (tc.cand != "" && (*r.CandidateServerID != tc.cand || *r.DataLossVerdict != tc.verdict)) {
			t.Errorf("%s: %+v", tc.name, r)
		}
		var got []string
		for _, b := range r.Blockers {
			got = append(got, b.Code)
		}
		if strings.Join(got, ",") != strings.Join(tc.blockers, ",") {
			t.Errorf("%s: blockers %v, want %v", tc.name, got, tc.blockers)
		}
	}
}

type fakeFailover struct {
	Failoverer
	mu        sync.Mutex
	statusErr error
	readyErr  error
	statuses  int
	readies   int
	state     string
	got       []failover.ReadinessGroup
}

func (f *fakeFailover) Status(context.Context) (failover.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses++
	return failover.Status{State: f.state}, f.statusErr
}

func (f *fakeFailover) Readiness(_ context.Context, groups []failover.ReadinessGroup) (map[int32]failover.Readiness, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readies++
	f.got = groups
	if f.readyErr != nil {
		return nil, f.readyErr
	}
	out := map[int32]failover.Readiness{}
	for _, g := range groups {
		out[g.Group] = failover.Readiness{Possible: true, Candidate: g.Members[0].Server, Verdict: "none", Blockers: []failover.Blocker{}}
	}
	return out, nil
}

type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func topologyWith() *api.ReplicationTopology {
	q, zero := "quorum", int64(0)
	return &api.ReplicationTopology{Groups: []api.ShardGroup{
		{ID: 1, Primary: &api.ReplicationMember{ServerID: "s1", Role: "primary", State: "running"}, Standbys: []api.ReplicationMember{standby("s2", "running", &q, &zero)}},
		{ID: 2, Standbys: []api.ReplicationMember{}},
	}}
}

// A failover status that cannot be read leaves the field out, says so in the log, and is not asked again for a few seconds (review F8); a group with no primary says why it cannot fail over.
func TestShowFailoverReadiness(t *testing.T) {
	var buf lockedBuf
	now := time.Now()
	f := &fakeFailover{state: "idle"}
	s := &Server{deps: Deps{Failover: f}, log: slog.New(slog.NewTextHandler(&buf, nil)), now: func() time.Time { return now }}
	v := topologyWith()
	s.showFailoverReadiness(context.Background(), v)
	if v.Groups[0].Failover == nil || !v.Groups[0].Failover.Possible || *v.Groups[0].Failover.CandidateServerID != "s2" {
		t.Fatalf("group 1: %+v", v.Groups[0].Failover)
	}
	if v.Groups[1].Failover == nil || v.Groups[1].Failover.Possible || len(v.Groups[1].Failover.Blockers) != 1 {
		t.Fatalf("group without a primary: %+v", v.Groups[1].Failover)
	}
	// A failover that runs.
	f.state = "running"
	now = now.Add(readinessTTL + time.Second)
	v = topologyWith()
	s.showFailoverReadiness(context.Background(), v)
	if v.Groups[0].Failover.Possible || v.Groups[0].Failover.Blockers[0].Code != "failover_in_progress" {
		t.Fatalf("running: %+v", v.Groups[0].Failover)
	}
	// The status cannot be read: the field is left out, logged once, and cached.
	f.statusErr = errors.New("system database is down")
	now = now.Add(readinessTTL + time.Second)
	before := f.statuses
	for i := 0; i < 3; i++ {
		v = topologyWith()
		s.showFailoverReadiness(context.Background(), v)
		if v.Groups[0].Failover != nil {
			t.Fatal("the field is reported although the status cannot be read")
		}
	}
	if n := f.statuses - before; n != 1 {
		t.Fatalf("the status was asked %d times within the cache period, want 1", n)
	}
	if c := strings.Count(buf.String(), "status of the failover cannot be read"); c != 1 {
		t.Fatalf("logged %d times:\n%s", c, buf.String())
	}
	// The judgement fails: the same.
	f.statusErr = nil
	f.readyErr = errors.New("catalog unreadable")
	now = now.Add(readinessTTL + time.Second)
	before = f.readies
	for i := 0; i < 3; i++ {
		v = topologyWith()
		s.showFailoverReadiness(context.Background(), v)
		if v.Groups[0].Failover != nil {
			t.Fatal("the field is reported although the state cannot be read")
		}
	}
	if n := f.readies - before; n != 1 {
		t.Fatalf("the readiness was asked %d times within the cache period, want 1", n)
	}
	if !strings.Contains(buf.String(), "catalog unreadable") {
		t.Fatalf("not logged:\n%s", buf.String())
	}
	// After the period it is asked again and reported.
	f.readyErr = nil
	now = now.Add(readinessTTL + time.Second)
	v = topologyWith()
	s.showFailoverReadiness(context.Background(), v)
	if v.Groups[0].Failover == nil {
		t.Fatal("not reported after the cache period")
	}
}
