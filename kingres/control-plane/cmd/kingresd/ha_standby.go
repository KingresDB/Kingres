// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/standby"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// standbyParts are the two halves of the standby machinery: the agent that runs on
// every server and the leader's side. They are made before the task engine (the
// engine needs the task definition) and started by startStandbys.
type standbyParts struct {
	agent  *standby.Agent
	leader *standby.Leader
	// leaseProbe is set by startLeases: the conditions of the lease manager that the monitor of this server raises
	// (oldPrimaryNotStopped). It is read at the time of each round, the monitor starts before the leases do.
	leaseProbe atomic.Pointer[func(ctx context.Context, now time.Time) ([]monitor.Condition, map[string]bool)]
}

// newStandbyParts builds the agent and the leader's side and connects them to the
// rest: the registry (the replication view reads the list through it), the
// membership manager (a server that goes takes its standbys with it) and the
// settings (a new replica count is acted on at once).
func newStandbyParts(cfg config.Config, svc *cluster.Service, self string, log *slog.Logger, auditFn func(context.Context, audit.Event),
	members *membership.Manager, opsSvc *ops.Ops, reg *ha.Registry) (*standbyParts, error) {
	agent, err := standby.NewAgent(&standby.Agent{Svc: svc, Self: self, DataDir: cfg.DataDir, Log: log, Audit: auditFn,
		Grace: cfg.HA.StandbySyncGrace, SlotWarn: cfg.HA.SlotWarnBytes, SlotLimit: cfg.HA.SlotLimitBytes, PortBase: cfg.HA.StandbyPortBase, PortEnd: cfg.HA.StandbyPortEnd})
	if err != nil {
		return nil, err
	}
	// The share of a standby made on a server the phase has touched is computed from the bounds of the system database (phase 20, design 13.3).
	if bound := failover.MaxCheckAge; cfg.HA.LeaseDuration+cfg.HA.LeaseMargin >= bound {
		// The check of a group that saw a synchronous standby streaming is counted up to the last moment a lost primary could act, which is its last heartbeat plus the lease and the margin: it can never be
		// within the limit then, and an automatic failover of a crashed primary always waits for a decision (issue 85).
		// The limit is the fixed 30 s: standby-sync-grace of this server does not raise it, the old primary's server may run with another value.
		log.Warn("lease-duration plus lease-margin is not shorter than 30 s: the verdict of a failover of a lost primary is always \"possible\", so an automatic failover waits for a decision",
			"leaseDuration", cfg.HA.LeaseDuration, "leaseMargin", cfg.HA.LeaseMargin)
	}
	agent.MemoryBounds = func(ctx context.Context) (instance.CalcParams, error) {
		return opsSvc.WarmupMemoryBounds(ctx, self, false)
	}
	sys := func(ctx context.Context, f func(c *pgx.Conn) error) error {
		c, err := svc.ServiceConn(ctx, sysdb.Database)
		if err != nil {
			return err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		return f(c)
	}
	l := standby.NewLeader(&standby.Leader{
		Self: self, Sys: sys, Agent: agent, Log: log, Audit: auditFn,
		Call:         members.Client.Do,
		StartTask:    opsSvc.StartTask,
		Preflight:    opsSvc.PreflightStandbyHost,
		ReplaceAfter: cfg.HA.StandbyReplaceAfter,
		Dead:         func(h string) bool { return h != self && reg.Liveness().State(h) == ha.PeerDead },
		ServiceConn:  svc.ServiceConn,
		// The catalog is written on the leader, which runs the primary of the map group.
		Registrar: &standby.PGRegistrar{Log: log, Conn: func(ctx context.Context) (*pgx.Conn, error) { return svc.ServiceConn(ctx, sysdb.Database) },
			Remote: func(ctx context.Context, host string, port int) (*pgx.Conn, error) {
				return svc.RemoteConn(ctx, host, port, sysdb.Database)
			},
			Skip:      func(host string) bool { return host != self && reg.Liveness().State(host) == ha.PeerDead },
			Databases: func(ctx context.Context) ([]string, error) { return catalogDatabases(ctx, svc, false) },
			DBConn:    func(ctx context.Context, db string) (*pgx.Conn, error) { return svc.ServiceConn(ctx, db) },
			DBRemote: func(ctx context.Context, host string, port int, db string) (*pgx.Conn, error) {
				return svc.RemoteConn(ctx, host, port, db)
			}},
		// The leader is read from the catalog with a query of its own, not through the shared
		// resolver: its cache must only ever be filled by the code that is meant to use it (a
		// server that is still joining would otherwise cache an empty answer from this loop).
		IsLeader: func(ctx context.Context) bool {
			var ok bool
			err := sys(ctx, func(c *pgx.Conn) error {
				return c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres.node WHERE group_id = 0 AND role = 'primary' AND is_active AND host = $1)`, self).Scan(&ok)
			})
			return err == nil && ok
		},
	})
	reg.SetStandbys(agent)
	members.Standbys = l
	// Enabling sharding on a database registers every primary of the cluster in its catalog under the system catalog's group ids (issue 84).
	if pr, ok := l.Registrar.(interface {
		EnsurePrimariesIn(ctx context.Context, db string) error
	}); ok {
		opsSvc.EnsureCatalogPrimaries = ensureNotInFailover(func(ctx context.Context) map[int32]bool {
			if l.Busy == nil { // set by the failover wiring, which is made after this
				return nil
			}
			return l.Busy(ctx)
		}, pr.EnsurePrimariesIn)
	}
	opsSvc.OnReplicaCount = func(ctx context.Context) (*task.Task, error) {
		eng := opsSvc.Engine()
		if eng == nil {
			l.Kick()
			return nil, nil
		}
		return l.ReconcileNow(ctx, eng.Get)
	}
	return &standbyParts{agent: agent, leader: l}, nil
}

// startStandbys registers the internal calls and starts the supervision of this
// server's standbys and, on whichever server is the leader, the reconcile loop.
func startStandbys(d *haDeps) error {
	p := d.Standby
	if p == nil {
		return nil
	}
	for _, key := range standby.Calls {
		d.Calls.Register(key, func(ctx context.Context, _ string, body []byte) (any, error) {
			return p.agent.HandleCall(ctx, key, body)
		})
	}
	p.agent.FailRewind = d.Fault.RewindFails
	p.agent.CreateDelay = d.Fault.StandbyCreateDelay
	p.agent.CopyPoint = d.Fault.StandbyCopyPoint
	d.WG.Add(2)
	go func() { defer d.WG.Done(); p.agent.Run(d.BG) }()
	go func() { defer d.WG.Done(); p.leader.Run(d.BG) }()
	return nil
}

// probesOf returns the monitor probes of the standby side (none without standbys).
func probesOf(p *standbyParts) []func(context.Context, time.Time) ([]monitor.Condition, map[string]bool) {
	if p == nil {
		return nil
	}
	return []func(context.Context, time.Time) ([]monitor.Condition, map[string]bool){p.agent.Probe,
		func(ctx context.Context, now time.Time) ([]monitor.Condition, map[string]bool) {
			f := p.leaseProbe.Load()
			if f == nil {
				return nil, nil
			}
			return (*f)(ctx, now)
		}}
}

// ensureNotInFailover wraps the registration of the primaries in the catalog of one database for a request: the leader skips its own check while a group is in a
// failover (its catalogs are being moved), and a request must not write them then either. busy may be nil (no failover machinery: nothing is busy).
func ensureNotInFailover(busy func(ctx context.Context) map[int32]bool, ensure func(ctx context.Context, db string) error) func(ctx context.Context, db string) error {
	return func(ctx context.Context, db string) error {
		if busy != nil {
			if groups := busy(ctx); len(groups) > 0 {
				return errors.New("a failover is running; the catalog of the database cannot be changed until it has finished, try again then")
			}
		}
		return ensure(ctx, db)
	}
}
