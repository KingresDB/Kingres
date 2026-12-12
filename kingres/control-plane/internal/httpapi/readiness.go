// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"fmt"
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// failoverReadiness is ShardGroup.failover (contract 0.10.0, design ha-phase5-part2 section 8.1): whether a failover of the group would be possible now. It is computed from
// the topology that was just read (the state of the instances and the last standby check: the sync state and the lag), without a call to any server. running says that a
// failover or a restore of the preferred primaries is unfinished: no other one starts then.
//
// The standby that would be promoted is the best running one that streams: a synchronous (quorum) one first, then the least behind, then by server id. The verdict is none when
// that standby is synchronous (every commit that was acknowledged is on it), possible when it is not, and unknown when its lag is not known. The verdict asyncOnly needs the
// durability of the databases and is not given here: the plan of the failover (dryRun) says it.
func failoverReadiness(g api.ShardGroup, running bool, checkedAt api.Time) api.FailoverReadiness {
	r := api.FailoverReadiness{Blockers: []api.FailoverBlocker{}, CheckedAt: checkedAt}
	gid := g.ID
	block := func(code, format string, a ...any) {
		r.Blockers = append(r.Blockers, api.FailoverBlocker{Code: code, ShardGroupID: &gid, Message: fmt.Sprintf(format, a...)})
	}
	if running {
		block("failover_in_progress", "A failover is running; another one cannot start until it ends.")
		return r
	}
	var ready []api.ReplicationMember
	for _, m := range g.Standbys {
		if m.State == "running" {
			ready = append(ready, m)
		}
	}
	if len(g.Standbys) == 0 {
		block("no_replica_available", "The group has no standby.")
		return r
	}
	if len(ready) == 0 {
		block("no_replica_available", "No standby of the group is running.")
		return r
	}
	rank := func(m api.ReplicationMember) int {
		if m.SyncState != nil && (*m.SyncState == "sync" || *m.SyncState == "quorum") {
			return 0
		}
		return 1
	}
	lag := func(m api.ReplicationMember) int64 {
		if m.LagBytes == nil {
			return 1 << 62
		}
		return *m.LagBytes
	}
	sort.SliceStable(ready, func(i, j int) bool {
		a, b := ready[i], ready[j]
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		if lag(a) != lag(b) {
			return lag(a) < lag(b)
		}
		return a.ServerID < b.ServerID
	})
	best := ready[0]
	r.Possible = true
	r.CandidateServerID = &best.ServerID
	verdict := "possible"
	switch {
	case best.LagBytes == nil:
		verdict = "unknown"
	case rank(best) == 0:
		verdict = "none"
	}
	r.DataLossVerdict = &verdict
	return r
}

// showFailoverReadiness adds ShardGroup.failover to every group. A server that cannot fail over (no failover service) or cannot read the status of a failover leaves it out,
// which the console reads as "not reported"; it never says "possible" without knowing that no failover runs.
func (s *Server) showFailoverReadiness(ctx context.Context, v *api.ReplicationTopology) {
	if s.deps.Failover == nil {
		return
	}
	st, err := s.deps.Failover.Status(ctx)
	if err != nil {
		return
	}
	running := st.State == "running" || st.State == "paused"
	for i := range v.Groups {
		r := failoverReadiness(v.Groups[i], running, v.GeneratedAt)
		v.Groups[i].Failover = &r
	}
}
