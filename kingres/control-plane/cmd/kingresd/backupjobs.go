// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// backupParts are the pieces of the backup tasks of one server (internal/backup/jobs): the worker that does what a task asks of this server, the tasks and the start of
// them, which only the manager leader uses.
type backupParts struct {
	worker     *jobs.Worker
	dispatcher *jobs.Dispatcher
	tasks      *jobs.Tasks
	starter    *jobs.Starter
	topology   jobs.Topology
	// service is the service of the operations; the schedules start their tasks through it.
	service *service.Service

	mu sync.Mutex
	bg context.Context
}

// newBackupParts makes the pieces. eng is the engine of this server; the data directory and the PostgreSQL programs are those of this server.
func newBackupParts(svc *cluster.Service, node *setup.Manager, opsSvc *ops.Ops, eng *native.Engine, serverHost, dataDir, binDir string, log *slog.Logger) *backupParts {
	p := &backupParts{}
	clusterID := func() string { return node.Snapshot().ClusterID }
	sys := func(ctx context.Context, f func(c *pgx.Conn) error) error {
		c, err := svc.SystemConn(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		return f(c)
	}
	p.worker = &jobs.Worker{Self: serverHost, Engine: eng, Instances: backupInstances{svc: svc, binDir: binDir}, DataDir: dataDir, Log: log.With("component", "backup-worker"),
		BG: p.background}
	topo := backupTopology{sys: sys}
	p.topology = topo
	p.dispatcher = &jobs.Dispatcher{Self: serverHost, Worker: p.worker, Topology: topo}
	p.tasks = &jobs.Tasks{Sys: sys, Peers: p.dispatcher, Engine: eng, ClusterID: clusterID, DataDir: dataDir}
	p.starter = &jobs.Starter{Engine: opsSvc.Engine, BG: p.background, Log: log.With("component", "backup-tasks")}
	return p
}

// background is the context of the jobs and the runs; setBackground gives it when kingresd has made it.
func (p *backupParts) background() context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bg == nil {
		return context.Background()
	}
	return p.bg
}

func (p *backupParts) setBackground(ctx context.Context) {
	p.mu.Lock()
	p.bg = ctx
	p.mu.Unlock()
}

// connect gives the dispatcher the client of the internal API.
func (p *backupParts) connect(call jobs.Caller) { p.dispatcher.Call = call }

// register answers the internal calls of the backup tasks on this server.
func (p *backupParts) register(calls *callTable) {
	for _, key := range jobs.Calls {
		calls.Register(key, func(ctx context.Context, _ string, body []byte) (any, error) {
			return p.worker.HandleCall(ctx, key, body)
		})
	}
}

// backupTopology reads the servers and the primaries of the groups from the catalogue of the cluster.
type backupTopology struct {
	sys func(ctx context.Context, f func(c *pgx.Conn) error) error
}

func (t backupTopology) Servers(ctx context.Context) ([]string, error) {
	var out []string
	err := t.sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT DISTINCT host FROM kingres.node WHERE is_active ORDER BY host`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				return err
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}

func (t backupTopology) Primaries(ctx context.Context) (map[int]string, error) {
	out := map[int]string{}
	err := t.sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT group_id, host FROM kingres.node WHERE role = 'primary' AND is_active`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var g int
			var h string
			if err := rows.Scan(&g, &h); err != nil {
				return err
			}
			out[g] = h
		}
		return rows.Err()
	})
	return out, err
}

// backupInstances finds the primary of a group among the instances of this server.
type backupInstances struct {
	svc    *cluster.Service
	binDir string
}

func (b backupInstances) PrimaryOf(ctx context.Context, group int) (jobs.Primary, error) {
	li, ok := b.svc.PrimaryOf(int32(group))   //nolint:gosec // a shard group number is small
	if !ok || li.Role.Group != int32(group) { //nolint:gosec // as above
		return jobs.Primary{}, jobs.ErrNoPrimaryHere
	}
	acc, err := b.svc.BackupAccessOf(li.ID)
	if err != nil {
		return jobs.Primary{}, err
	}
	c, err := b.svc.InstanceConn(ctx, li.ID, "postgres")
	if err != nil {
		return jobs.Primary{}, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var sid string
	if err := c.QueryRow(ctx, `SELECT system_identifier::text FROM pg_control_system()`).Scan(&sid); err != nil {
		return jobs.Primary{}, err
	}
	return jobs.Primary{SystemIdentifier: sid, Ref: engine.InstanceRef{ID: li.ID, Role: "primary", BinDir: b.binDir, Host: acc.Socket, Port: acc.Port, User: instance.ServiceRole,
		Password: engine.Secret(acc.Password)}}, nil
}

// definitions are the task definitions that the engine registers.
func (p *backupParts) definitions() []task.Definition { return p.tasks.Definitions() }

// startScheduler runs the tick that starts the scheduled runs, expiries and restore points (design 11.1), on the manager leader only.
func (p *backupParts) startScheduler(ctx context.Context, wg *sync.WaitGroup, isLeader func(ctx context.Context) bool, log *slog.Logger) {
	t := &schedule.Ticker{Sys: p.tasks.Sys, Starter: service.ScheduleStarter{S: p.service}, IsLeader: isLeader, Every: time.Minute, Log: log.With("component", "backup-schedule")}
	wg.Add(1)
	go func() { defer wg.Done(); t.Run(ctx) }()
}

// startResumer runs the resumer of the tasks that the poll loop took over, on the manager leader only.
func (p *backupParts) startResumer(ctx context.Context, wg *sync.WaitGroup, isLeader func(ctx context.Context) bool) {
	r := &jobs.Resumer{Starter: p.starter, IsLeader: isLeader, Every: 30 * time.Second}
	wg.Add(1)
	go func() { defer wg.Done(); r.Run(ctx) }()
}
