// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
)

// readinessCache keeps the status of the failover for a few seconds, and remembers that it could not be read for as long, so that a topology that is polled does not ask (and log) on every request.
type readinessCache struct {
	mu      sync.Mutex
	at      time.Time
	failAt  time.Time // when the readiness of the groups could not be judged (kept for readinessTTL)
	running bool
	err     error
}

// readinessTTL is how long a status, or the failure to read it, is kept.
const readinessTTL = 5 * time.Second

// failoverRunning reads whether a failover or a restore is unfinished (cached). An error is cached too and logged once per period.
func (s *Server) failoverRunning(ctx context.Context) (bool, error) {
	c := &s.readiness
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && s.now().Sub(c.at) < readinessTTL {
		return c.running, c.err
	}
	st, err := s.deps.Failover.Status(ctx)
	c.at, c.err = s.now(), err
	c.running = err == nil && (st.State == "running" || st.State == "paused")
	if err != nil {
		s.log.Warn("the failover readiness of the shard groups is left out of the topology: the status of the failover cannot be read", "error", err)
	}
	return c.running, c.err
}

// failoverReadinessOf maps the readiness of the failover package (the choice and the verdict of the planner, and the refusals of the preflight that need no call to a server) to
// ShardGroup.failover. A failover that runs blocks every group: no other one starts then.
func failoverReadinessOf(g api.ShardGroup, rd failover.Readiness, running bool, checkedAt api.Time) api.FailoverReadiness {
	r := api.FailoverReadiness{Blockers: []api.FailoverBlocker{}, CheckedAt: checkedAt}
	gid := g.ID
	if running {
		r.Blockers = append(r.Blockers, api.FailoverBlocker{Code: "failover_in_progress", ShardGroupID: &gid, Message: "A failover is running; another one cannot start until it ends."})
		return r
	}
	for _, b := range rd.Blockers {
		r.Blockers = append(r.Blockers, api.FailoverBlocker{Code: b.Code, ShardGroupID: b.ShardGroupID, Message: b.Message})
	}
	if rd.Candidate != "" {
		c, v := rd.Candidate, rd.Verdict
		r.CandidateServerID, r.DataLossVerdict = &c, &v
	}
	r.Possible = rd.Possible && len(r.Blockers) == 0
	return r
}

// showFailoverReadiness adds ShardGroup.failover to every group. A server that cannot fail over (no failover service) or cannot read the state it needs leaves it out, which the
// console reads as "not reported" (the reason is logged); it never says "possible" without knowing that no failover runs.
func (s *Server) showFailoverReadiness(ctx context.Context, v *api.ReplicationTopology) {
	if s.deps.Failover == nil {
		return
	}
	running, err := s.failoverRunning(ctx)
	if err != nil {
		return
	}
	var in []failover.ReadinessGroup
	for _, g := range v.Groups {
		if g.Primary == nil {
			continue
		}
		rg := failover.ReadinessGroup{Group: g.ID, Primary: g.Primary.ServerID}
		for _, m := range g.Standbys {
			ss := ""
			if m.SyncState != nil {
				ss = *m.SyncState
			}
			rg.Members = append(rg.Members, failover.ReadinessMember{Server: m.ServerID, Running: m.State == "running", LagBytes: m.LagBytes, SyncState: ss})
		}
		in = append(in, rg)
	}
	var judged map[int32]failover.Readiness
	if len(in) > 0 {
		c := &s.readiness
		c.mu.Lock()
		skip := !c.failAt.IsZero() && s.now().Sub(c.failAt) < readinessTTL
		c.mu.Unlock()
		if skip {
			return
		}
		if judged, err = s.deps.Failover.Readiness(ctx, in); err != nil {
			c.mu.Lock()
			c.failAt = s.now()
			c.mu.Unlock()
			s.log.Warn("the failover readiness of the shard groups is left out of the topology: the state of the cluster cannot be read", "error", err)
			return
		}
	}
	for i := range v.Groups {
		g := v.Groups[i]
		if g.Primary == nil {
			gid := g.ID
			v.Groups[i].Failover = &api.FailoverReadiness{Blockers: []api.FailoverBlocker{{Code: "unprocessable", ShardGroupID: &gid, Message: "The group has no running primary; there is nothing to fail over."}}, CheckedAt: v.GeneratedAt}
			continue
		}
		r := failoverReadinessOf(g, judged[g.ID], running, v.GeneratedAt)
		v.Groups[i].Failover = &r
	}
}
