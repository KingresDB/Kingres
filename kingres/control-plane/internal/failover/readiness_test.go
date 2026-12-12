// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"testing"
	"time"
)

func rm(server string, running bool, sync string, lag int64) ReadinessMember {
	l := lag
	return ReadinessMember{Server: server, Running: running, LagBytes: &l, SyncState: sync}
}

// base is a healthy group 1 of server s1 with the standbys s2 and s3, registered in the catalog.
func base() readinessFacts {
	return readinessFacts{
		Group:       ReadinessGroup{Group: 1, Primary: "s1", Members: []ReadinessMember{rm("s2", true, "quorum", 0), rm("s3", true, "async", 100)}},
		Recs:        []StandbyRec{{ID: 10, Group: 1, Server: "s2", State: "ready", CatalogNode: 5}, {ID: 11, Group: 1, Server: "s3", State: "ready", CatalogNode: 6}},
		Nodes:       []Node{{ID: 5, Group: 1, Host: "s2", Role: "standby"}, {ID: 6, Group: 1, Host: "s3", Role: "standby"}},
		Facts:       GroupFacts{SyncStreaming: true, LastKnownAge: 5 * time.Second, PrimaryPlanned: 2},
		PrimaryLive: "live",
	}
}

func codes(r Readiness) []string {
	var out []string
	for _, b := range r.Blockers {
		out = append(out, b.Code)
	}
	return out
}

// The readiness is the planner's answer on the facts the leader holds: it never says none or possible where Choose would find a loss, and never possible where the preflight refuses.
func TestJudgeReadiness(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mod       func(f *readinessFacts)
		possible  bool
		candidate string
		verdict   string
		blockers  []string
	}{
		{"healthy synchronous group", func(f *readinessFacts) {}, true, "s2", VerdictNone, nil},
		{"stale check (over 30 s)", func(f *readinessFacts) { f.Facts.LastKnownAge = 31 * time.Second }, true, "s2", VerdictPossible, nil},
		{"age exactly at the bound still counts", func(f *readinessFacts) { f.Facts.LastKnownAge = MaxCheckAge }, true, "s2", VerdictNone, nil},
		{"no synchronous standby streamed at the last check", func(f *readinessFacts) { f.Facts.SyncStreaming = false }, true, "s2", VerdictPossible, nil},
		{"async databases", func(f *readinessFacts) { f.Facts.AsyncDatabases = []string{"db1"} }, true, "s2", VerdictAsyncOnly, nil},
		{"quorum k of n: the check says none streamed", func(f *readinessFacts) {
			f.Group.Members = []ReadinessMember{rm("s2", true, "quorum", 0), rm("s3", true, "quorum", 0)}
			f.Facts.SyncStreaming = false
		}, true, "s2", VerdictPossible, nil},
		{"an unreadable standby (stopped) makes the verdict unknown", func(f *readinessFacts) { f.Group.Members[1] = rm("s3", false, "", 0) }, true, "s2", VerdictUnknown, nil},
		{"an unreadable standby (lag unknown)", func(f *readinessFacts) { f.Group.Members[1] = ReadinessMember{Server: "s3", Running: true} }, true, "s2", VerdictUnknown, nil},
		{"every standby unreadable", func(f *readinessFacts) {
			f.Group.Members = []ReadinessMember{rm("s2", false, "", 0), rm("s3", false, "", 0)}
		}, false, "", VerdictUnknown, []string{CodeStandbyUnreadable}},
		{"a standby that runs but is not ready is no candidate", func(f *readinessFacts) { f.Recs[0].State = "creating" }, true, "s3", VerdictNone, nil},
		{"no ready standby", func(f *readinessFacts) { f.Recs = nil }, false, "", "", []string{"no_replica_available"}},
		{"a ready standby that is not in the catalog", func(f *readinessFacts) { f.Recs[0].CatalogNode = 0; f.Recs[1].CatalogNode = 0 }, false, "", "", []string{"cluster_inconsistent", "cluster_inconsistent"}},
		{"one standby not registered, the other ready", func(f *readinessFacts) { f.Recs[0].CatalogNode = 0 }, false, "s3", VerdictNone, []string{"cluster_inconsistent"}},
		{"catalog knows the node as another role", func(f *readinessFacts) { f.Nodes[0].Role = "primary" }, false, "s3", VerdictNone, []string{"cluster_inconsistent"}},
		{"rebalance in progress", func(f *readinessFacts) {
			f.Cluster = []Blocker{{Code: "rebalance_in_progress", Message: "x"}}
		}, false, "s2", VerdictNone, []string{"rebalance_in_progress"}},
		{"no majority heard", func(f *readinessFacts) { f.Cluster = []Blocker{{Code: "quorum_unavailable", Message: "x"}} }, false, "s2", VerdictNone, []string{"quorum_unavailable"}},
		{"the primary's server is dead and its plan is not known", func(f *readinessFacts) { f.PrimaryLive = "dead"; f.Facts.PrimaryPlanned = 0 }, false, "s2", VerdictNone, []string{"cluster_inconsistent"}},
		{"the primary's server is dead and its plan is known", func(f *readinessFacts) { f.PrimaryLive = "dead" }, true, "s2", VerdictNone, nil},
		// The order of the candidates is the one of Choose: the highest position (the least lag), then a synchronous standby, a potential one before an async one, the preferred server,
		// the nearest in the ring, the lowest id.
		{"the least lag wins over a synchronous standby", func(f *readinessFacts) {
			f.Group.Members = []ReadinessMember{rm("s2", true, "quorum", 500), rm("s3", true, "async", 0)}
		}, true, "s3", VerdictNone, nil},
		{"a tie in the lag: the synchronous standby", func(f *readinessFacts) {
			f.Group.Members = []ReadinessMember{rm("s2", true, "async", 0), rm("s3", true, "sync", 0)}
		}, true, "s3", VerdictNone, nil},
		{"a tie: a potential standby before an async one", func(f *readinessFacts) {
			f.Group.Members = []ReadinessMember{rm("s2", true, "async", 0), rm("s3", true, "potential", 0)}
		}, true, "s3", VerdictNone, nil},
		{"a tie with no synchronous state: the preferred server", func(f *readinessFacts) {
			f.Group.Members = []ReadinessMember{rm("s2", true, "async", 0), rm("s3", true, "async", 0)}
			f.Preferred = func(s string) bool { return s == "s3" }
		}, true, "s3", VerdictNone, nil},
		{"a tie: the nearest in the ring", func(f *readinessFacts) {
			f.Group.Members = []ReadinessMember{rm("s2", true, "async", 0), rm("s3", true, "async", 0)}
			f.Ring = func(_, to string) int {
				if to == "s3" {
					return 1
				}
				return 2
			}
		}, true, "s3", VerdictNone, nil},
		{"a full tie: the lowest standby id", func(f *readinessFacts) {
			f.Group.Members = []ReadinessMember{rm("s2", true, "async", 0), rm("s3", true, "async", 0)}
		}, true, "s2", VerdictNone, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := base()
			tc.mod(&f)
			r := judgeReadiness(f)
			if r.Possible != tc.possible || r.Candidate != tc.candidate || (tc.verdict != "" && r.Verdict != tc.verdict) {
				t.Fatalf("possible=%v candidate=%q verdict=%q (%s), blockers %v", r.Possible, r.Candidate, r.Verdict, r.Message, codes(r))
			}
			got := codes(r)
			if len(got) != len(tc.blockers) {
				t.Fatalf("blockers %v, want %v", got, tc.blockers)
			}
			for i := range got {
				if got[i] != tc.blockers[i] {
					t.Fatalf("blockers %v, want %v", got, tc.blockers)
				}
			}
			for _, b := range r.Blockers {
				if b.ShardGroupID == nil || *b.ShardGroupID != 1 {
					t.Fatalf("blocker without the group: %+v", b)
				}
			}
		})
	}
}
