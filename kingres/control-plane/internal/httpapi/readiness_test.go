// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func standby(server, state string, sync *string, lag *int64) api.ReplicationMember {
	return api.ReplicationMember{ServerID: server, Role: "standby", State: state, SyncState: sync, LagBytes: lag}
}

func TestFailoverReadiness(t *testing.T) {
	q, a, zero, big := "quorum", "async", int64(0), int64(5000)
	for _, tc := range []struct {
		name     string
		g        api.ShardGroup
		running  bool
		possible bool
		cand     string
		verdict  string
		blocker  string
	}{
		{"no standby", api.ShardGroup{ID: 1}, false, false, "", "", "no_replica_available"},
		{"standby down", api.ShardGroup{ID: 1, Standbys: []api.ReplicationMember{standby("s2", "stopped", nil, nil)}}, false, false, "", "", "no_replica_available"},
		{"failover running", api.ShardGroup{ID: 1, Standbys: []api.ReplicationMember{standby("s2", "running", &q, &zero)}}, true, false, "", "", "failover_in_progress"},
		{"synchronous standby", api.ShardGroup{ID: 1, Standbys: []api.ReplicationMember{standby("s2", "running", &q, &zero)}}, false, true, "s2", "none", ""},
		{"async standby", api.ShardGroup{ID: 1, Standbys: []api.ReplicationMember{standby("s2", "running", &a, &big)}}, false, true, "s2", "possible", ""},
		{"lag unknown", api.ShardGroup{ID: 1, Standbys: []api.ReplicationMember{standby("s2", "running", nil, nil)}}, false, true, "s2", "unknown", ""},
		{"the synchronous one is chosen", api.ShardGroup{ID: 1, Standbys: []api.ReplicationMember{standby("s2", "running", &a, &zero), standby("s3", "running", &q, &big)}}, false, true, "s3", "none", ""},
	} {
		r := failoverReadiness(tc.g, tc.running, api.Time{})
		if r.Possible != tc.possible {
			t.Errorf("%s: possible = %v", tc.name, r.Possible)
		}
		if tc.possible {
			if r.CandidateServerID == nil || *r.CandidateServerID != tc.cand || r.DataLossVerdict == nil || *r.DataLossVerdict != tc.verdict || len(r.Blockers) != 0 {
				t.Errorf("%s: %+v", tc.name, r)
			}
		} else if len(r.Blockers) != 1 || r.Blockers[0].Code != tc.blocker || r.CandidateServerID != nil {
			t.Errorf("%s: %+v", tc.name, r)
		}
	}
}
