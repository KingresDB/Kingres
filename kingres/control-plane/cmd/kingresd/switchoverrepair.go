// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/leader"
)

// repairPorts reads the cluster for the loop that undoes what a switchover left held (failover.Repair, review F4-02). It runs on every
// server and acts only on the manager leader.
type repairPorts struct {
	mf      *mapFailover
	fos     *failover.Service
	leaders *leader.Resolver
	self    string
	log     *slog.Logger
	epochs  func(context.Context) (map[int32]failover.GroupEpoch, error)
	dataDir string // of kingresd: the marker of a restore is below it
}

func newSwitchoverRepair(mf *mapFailover, fos *failover.Service, leaders *leader.Resolver, self string, log *slog.Logger,
	epochs func(context.Context) (map[int32]failover.GroupEpoch, error), dataDir string) *failover.Repair {
	return &failover.Repair{P: &repairPorts{mf: mf, fos: fos, leaders: leaders, self: self, log: log, epochs: epochs, dataDir: dataDir}}
}

func (p *repairPorts) Log(msg string, kv ...any) { p.log.Info(msg, kv...) }

func (p *repairPorts) Primaries(ctx context.Context) (map[int32]string, error) {
	if id, err := p.leaders.Get(ctx); err != nil || id != p.self {
		return nil, nil // not the leader: nothing is repaired from here
	}
	nodes, err := p.mf.cat.Nodes(ctx, failover.SystemDB)
	if err != nil {
		return nil, err
	}
	out := map[int32]string{}
	for _, n := range nodes {
		if n.Role == "primary" && n.Group != 0 {
			out[n.Group] = n.Host
		}
	}
	return out, nil
}

func (p *repairPorts) State(ctx context.Context, server string, group int32) (failover.State, error) {
	return p.mf.peers.State(ctx, server, group)
}

func (p *repairPorts) TopEpoch(ctx context.Context, group int32) (int64, string, error) {
	return p.mf.peers.TopEpoch(ctx, group)
}

func (p *repairPorts) Term(ctx context.Context) (int64, error) {
	term, _, err := p.mf.cat.Status(ctx, failover.SystemDB)
	return term, err
}

func (p *repairPorts) Servers(ctx context.Context) ([]string, error) { return p.mf.members(ctx) }

func (p *repairPorts) Resume(ctx context.Context, server string, group int32, term int64, proven failover.GroupEpoch, unpromoted []string) error {
	return p.mf.peers.Resume(ctx, server, failover.ResumeRequest{Group: group, ExpectedTerm: term, Unpromoted: unpromoted, ProvenEpoch: proven.Epoch, ProvenOwner: proven.Owner})
}

func (p *repairPorts) Epochs(ctx context.Context) (map[int32]failover.GroupEpoch, error) {
	return p.epochs(ctx)
}

func (p *repairPorts) LastFailover(ctx context.Context, group int32) int64 {
	return p.fos.LastTaskOf(ctx, group)
}

func (p *repairPorts) Retake(ctx context.Context, server string, r failover.RetakeRequest) error {
	return p.mf.peers.Retake(ctx, server, r)
}

func (p *repairPorts) Unquiesce(ctx context.Context, server string, group int32, term int64) error {
	return p.mf.peers.Unquiesce(ctx, server, failover.QuiesceRequest{Group: group, ExpectedTerm: term})
}

func (p *repairPorts) Busy(ctx context.Context) (failover.BusyGroups, error) {
	b, err := p.fos.Busy(ctx)
	if err != nil {
		return b, err
	}
	err = restoreBusy(&b, p.dataDir)
	return b, err
}

// restoreBusy adds the groups that a restore holds. A restore of the cluster stops the clients with the same hold rules as a switchover, and what they
// wrote if they were let in would be lost with the restore. Its marker is on every server before the hold and until after the release, also while the
// system database with the task is the one that is replaced, so the marker is read and not the task. One that cannot be read is an error, which
// stops this pass of the repair.
func restoreBusy(b *failover.BusyGroups, dataDir string) error {
	m, ok, err := restorestate.ReadMarker(dataDir)
	switch {
	case err != nil:
		return err
	case !ok:
	case m.Scope == restorestate.ScopeCluster || m.GroupID == 0:
		b.All = true
	default:
		b.Add(int32(m.GroupID)) //nolint:gosec // a group is small
	}
	return nil
}
