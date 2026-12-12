// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"fmt"
)

// ReadinessMember is what the topology says of a standby: the process state, the sync state at the last standby check of the leader and the lag.
type ReadinessMember struct {
	Server    string
	Running   bool
	LagBytes  *int64
	SyncState string
}

// ReadinessGroup is one group for Readiness: its primary's server and the standbys of the topology.
type ReadinessGroup struct {
	Group   int32
	Primary string
	Members []ReadinessMember
}

// Readiness is whether a failover (the request a client would send for the primary's server, without allowDataLoss) would start for the group, judged from state the leader holds
// without a call to another server.
type Readiness struct {
	// Possible says that none of the checks that are made refuses the request and that a standby would be promoted. When Verdict is not none the request also needs allowDataLoss.
	Possible  bool
	Candidate string
	// Verdict is the data loss verdict of Choose (VerdictNone and the others); "" when no standby would be promoted.
	Verdict  string
	Message  string
	Blockers []Blocker
}

// readinessFacts is everything judgeReadiness depends on (a pure function, tested by table).
type readinessFacts struct {
	Group   ReadinessGroup
	Recs    []StandbyRec
	Nodes   []Node
	Facts   GroupFacts
	Cluster []Blocker // refusals that hold for the whole cluster (quorum, rebalance)
	// PrimaryLive is this server's view of the primary's server.
	PrimaryLive string
	Preferred   func(server string) bool
	Ring        func(from, to string) int
}

// syntheticBase is the position the lag is taken from: the planner reads real positions at the time of the failover, the readiness has only the lag of the last check, and the order of the
// positions is the order of the lags.
const syntheticBase = uint64(1) << 44

// judgeReadiness applies, to the facts the leader holds, the refusals of Preflight that need no call to another server and the choice and the verdict of Choose (the same functions the dry
// run uses), so that the answer never says that a failover is possible, or that it loses nothing, where the planner would refuse it or find a loss. The checks that need a call to a server
// are not made (see Service.Readiness).
func judgeReadiness(f readinessFacts) Readiness {
	g := f.Group.Group
	gid := g
	out := Readiness{Blockers: []Blocker{}}
	block := func(code, format string, a ...any) {
		out.Blockers = append(out.Blockers, Blocker{Code: code, ShardGroupID: &gid, Message: fmt.Sprintf(format, a...)})
	}
	for _, b := range f.Cluster {
		b.ShardGroupID = &gid
		out.Blockers = append(out.Blockers, b)
	}
	nodeSet := map[int32]Node{}
	for _, n := range f.Nodes {
		nodeSet[n.ID] = n
	}
	var ready []StandbyRec
	for _, s := range f.Recs {
		if s.State != "ready" {
			continue
		}
		if s.CatalogNode == 0 {
			block("cluster_inconsistent", "The standby %d of shard group %d is not registered in the sharding catalog yet; the failover cannot promote it.", s.ID, g)
			continue
		}
		if n, ok := nodeSet[s.CatalogNode]; !ok || n.Role != "standby" || n.Group != g {
			block("cluster_inconsistent", "The standby %d of shard group %d is recorded in the catalog as node %d, which the catalog does not know as a standby of the group.", s.ID, g, s.CatalogNode)
			continue
		}
		ready = append(ready, s)
	}
	if len(ready) == 0 && len(out.Blockers) == len(f.Cluster) {
		block("no_replica_available", "Shard group %d has no standby that is ready to take over.", g)
	}
	if f.PrimaryLive == "dead" && f.Facts.PrimaryPlanned == 0 {
		block("cluster_inconsistent", "Server %s does not answer, and the leader has no proof that it knew of a standby of shard group %d at its last check; the request would need allowDataLoss.", f.Group.Primary, g)
	}
	if len(ready) == 0 {
		return out
	}
	byServer := map[string]ReadinessMember{}
	for _, m := range f.Group.Members {
		byServer[m.Server] = m
	}
	cands := make([]Candidate, 0, len(ready))
	for _, s := range ready {
		m, ok := byServer[s.Server]
		c := Candidate{StandbyID: s.ID, Server: s.Server, Preferred: f.Preferred != nil && f.Preferred(s.Server), SyncState: m.SyncState}
		if f.Ring != nil {
			c.RingDist = f.Ring(f.Group.Primary, s.Server)
		}
		switch {
		case !ok || !m.Running:
			c.Err = "its instance does not run"
		case m.LagBytes == nil:
			c.Err = "its lag is not known"
		default:
			lsn := FormatLSN(syntheticBase - uint64(max(*m.LagBytes, 0)))
			c.Readable = true
			c.Pos = Position{Server: s.Server, Group: g, InRecovery: true, Timeline: 1, ReceiveLsn: lsn, ReplayLsn: lsn, ReceiverState: "streaming", SystemIdentifier: "readiness"}
		}
		cands = append(cands, c)
	}
	ch := Choose(ChooseInput{Candidates: cands, Facts: f.Facts})
	out.Verdict, out.Message = ch.Verdict, ch.Message
	if ch.Chosen == nil {
		out.Verdict = VerdictUnknown
		block(CodeStandbyUnreadable, "%s", ch.Message)
		return out
	}
	out.Candidate = ch.Chosen.Server
	out.Possible = len(out.Blockers) == 0
	return out
}

// Readiness answers, for each group, whether a failover would be possible now, from what the leader holds (its records of the standbys and of the last standby check, the catalog, the
// liveness view, the settings): no call to another server, so it is cheap enough for the topology. It makes the checks of the preflight that need no such call (a majority of the
// servers heard, no rebalance running, the standbys registered in the catalog, the primary's server heard) and takes the choice and the verdict from Choose. It does not make the checks that
// ask the servers: equal lease settings and the version of every server, that a watchdog runs next to the primary, the synchronous names the primary lists, the registration of a standby
// in every database, and the positions of the standbys (the lag of the last check stands in for them). A dry run of the failover (plan) makes all of them.
func (s *Service) Readiness(ctx context.Context, groups []ReadinessGroup) (map[int32]Readiness, error) {
	r := s.Runner
	var cluster []Blocker
	members, err := r.Plan.Members(ctx)
	if err != nil {
		return nil, err
	}
	if !r.hearsMajority(ctx, members) {
		cluster = append(cluster, Blocker{Code: "quorum_unavailable", Message: "This server cannot reach a majority of the servers, so no shard group can be handed to another server safely."})
	}
	running, err := r.Plan.RebalanceRunning(ctx)
	if err != nil {
		return nil, err
	}
	if running {
		cluster = append(cluster, Blocker{Code: "rebalance_in_progress", Message: "A rebalance is running; stop it first (the failover does not stop it in this version)."})
	}
	nodes, err := r.Cat.Nodes(ctx, SystemDB)
	if err != nil {
		return nil, err
	}
	out := map[int32]Readiness{}
	for _, g := range groups {
		recs, err := r.Plan.Standbys(ctx, g.Group)
		if err != nil {
			return nil, err
		}
		facts, err := r.Plan.Facts(ctx, g.Group)
		if err != nil {
			return nil, err
		}
		g := g
		out[g.Group] = judgeReadiness(readinessFacts{Group: g, Recs: recs, Nodes: nodes, Facts: facts, Cluster: cluster, PrimaryLive: r.Plan.Live(ctx, g.Primary),
			Preferred: func(server string) bool { return r.Plan.Preferred(ctx, g.Group, server) }, Ring: r.Plan.Ring})
	}
	return out, nil
}
