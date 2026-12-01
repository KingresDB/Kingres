// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// Warmup returns the part of Warm-up (phase 20) that lives in the system database of the control plane: its settings, its policies and its runs.
// It reads the settings at every call and keeps no copy of a switch (rule 1 of the design). It is only used on the manager leader: the
// REST operations of the phase are leader operations, a follower forwards them.
func (o *Ops) Warmup() *warmup.Core {
	o.warmupOnce.Do(func() {
		c := warmup.New(func(ctx context.Context, f func(tx pgx.Tx) error) error {
			return o.asService(ctx, sysdb.Database, f)
		})
		c.Service.OnChange = func(ctx context.Context, before, after warmup.Settings) {
			if h := o.OnWarmupChange; h != nil {
				h(ctx, before, after)
			}
		}
		o.warmupCore = c
	})
	return o.warmupCore
}

// WarmupServerKnown says whether the control plane knows a server (the per-server overrides are kept for known servers only).
func (o *Ops) WarmupServerKnown(ctx context.Context, serverID string) (bool, error) {
	known := false
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.server WHERE server_id = $1)`, serverID).Scan(&known)
	})
	return known, err
}

// UseWarmup replaces the part of Warm-up that lives in the system database; it is the seam of the tests of the HTTP layer, which have no
// system database. It must be called before the first use of Warmup.
func (o *Ops) UseWarmup(c *warmup.Core) {
	o.warmupOnce.Do(func() { o.warmupCore = c })
}

// WarmupInspect is what the writes of a policy need of the servers: the inspect of every server, in parallel. A server that cannot be reached makes
// the answer an error (a figure that was not read is never replaced by a guess).
type WarmupInspectRemote interface {
	Inspect(ctx context.Context, server string, req wire.WarmInspectRequest) (wire.WarmInspectResponse, error)
}

// warmupInspector is the Inspector of the leader over the servers of the cluster.
type warmupInspector struct{ o *Ops }

func (w warmupInspector) Inspect(ctx context.Context, req wire.WarmInspectRequest) ([]warmup.ServerInspect, error) {
	if w.o.WarmInspector == nil {
		return nil, fmt.Errorf("this server cannot inspect the instances")
	}
	servers := w.o.preloadServers(ctx)
	out := make([]warmup.ServerInspect, len(servers))
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := w.o.WarmInspector.Inspect(ctx, s, req)
			out[i], errs[i] = warmup.ServerInspect{ServerID: s, Instances: r.Instances, Memory: r.Memory}, err
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Servers lists the servers of the cluster (the keeper probes them one by one, so that a server that is down does not stop the probe of the others).
func (w warmupInspector) Servers(ctx context.Context) []string { return w.o.preloadServers(ctx) }

// InspectServer reads one server.
func (w warmupInspector) InspectServer(ctx context.Context, server string, req wire.WarmInspectRequest) (warmup.ServerInspect, error) {
	if w.o.WarmInspector == nil {
		return warmup.ServerInspect{}, fmt.Errorf("this server cannot inspect the instances")
	}
	r, err := w.o.WarmInspector.Inspect(ctx, server, req)
	return warmup.ServerInspect{ServerID: server, Instances: r.Instances, Memory: r.Memory}, err
}

// WarmupInspector returns the Inspector of the leader.
func (o *Ops) WarmupInspector() warmup.Inspector { return warmupInspector{o: o} }

// WarmupMemoryRemote is the stage, check and revert of the staged memory on one server (POST /memory/stage).
type WarmupMemoryRemote interface {
	MemoryStage(ctx context.Context, server string, req wire.MemoryStageRequest) (wire.MemoryStageResponse, error)
}
