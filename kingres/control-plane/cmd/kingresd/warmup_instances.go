// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/serverinfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup/local"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// warmupInstances is the view of the instances of this server that the server side of Warm-up needs, over the cluster service: the sessions are
// opened as the service role with ServiceConnAtApp, named kingres-warmup or kingres-warmup-read, read-only, with the lock and statement timeouts of
// their kind, on top of the forced search path pg_catalog.
type warmupInstances struct{ svc *cluster.Service }

func (w warmupInstances) List() []local.InstanceRef {
	var out []local.InstanceRef
	for _, li := range w.svc.LocalInstances() {
		if li.Port == 0 || li.Unfinished {
			continue // a copy that is not complete has no port to dial
		}
		out = append(out, local.InstanceRef{ID: li.ID, Port: li.Port, Role: li.Role.Role, Group: int(li.Role.Group)})
	}
	return out
}

func (w warmupInstances) Open(ctx context.Context, ref local.InstanceRef, db string, kind local.SessionKind, lock, statement time.Duration) (local.Conn, error) {
	app, params := local.StartupParams(kind, lock, statement)
	c, err := w.svc.ServiceConnAtApp(ctx, ref.ID, ref.Port, db, app, params)
	if err != nil {
		return nil, err
	}
	return conn{c}, nil
}

type conn struct{ *pgx.Conn }

func (c conn) Close(ctx context.Context) error { return c.Conn.Close(ctx) }

// warmupInstaller runs a phase of the install on this server directly and on another one over the internal API.
type warmupInstaller struct {
	self    string
	local   *local.Server
	members *membership.Manager
}

func (w warmupInstaller) Install(ctx context.Context, server string, req wire.WarmInstallRequest) (wire.WarmInstallResponse, error) {
	if server == w.self {
		return w.local.Install(ctx, req), nil
	}
	return w.members.WarmInstall(ctx, server, req)
}

// Inspect runs the inspect on this server directly and on another one over the internal API.
func (w warmupInstaller) Inspect(ctx context.Context, server string, req wire.WarmInspectRequest) (wire.WarmInspectResponse, error) {
	if server == w.self {
		return w.local.Inspect(ctx, req), nil
	}
	return w.members.WarmInspect(ctx, server, req)
}

// Slice runs one slice on this server directly and on another one over the internal API.
func (w warmupInstaller) Slice(ctx context.Context, server string, req wire.WarmSliceRequest) (wire.WarmSliceResponse, error) {
	if server == w.self {
		return w.local.Slice(ctx, req), nil
	}
	return w.members.WarmSlice(ctx, server, req)
}

// Stop ends the slices of a token (or every slice) on this server directly and on another one over the internal API.
func (w warmupInstaller) Stop(ctx context.Context, server string, req wire.WarmStopRequest) error {
	if server == w.self {
		w.local.Stop(req)
		return nil
	}
	return w.members.WarmStop(ctx, server, req)
}

// StopAutoPrewarm ends the load of the automatic prewarm on this server directly and on another one over the internal API.
func (w warmupInstaller) StopAutoPrewarm(ctx context.Context, server string, req wire.AutoPrewarmStopRequest) (wire.AutoPrewarmStopResponse, error) {
	if server == w.self {
		return w.local.StopAutoPrewarm(ctx, req), nil
	}
	return w.members.WarmStopAutoPrewarm(ctx, server, req)
}

// warmupMemory gives the server side of Warm-up the managed settings, the staged records and the memory of the machine.
type warmupMemory struct{ svc *cluster.Service }

func (w warmupMemory) Settings(id int) (instance.ManagedSettings, error) {
	return w.svc.Manager().Settings(id)
}

func (w warmupMemory) Stage(id int, st instance.MemoryState, taskID int64, revision string, now time.Time) error {
	return w.svc.Manager().Stage(id, st, taskID, revision, now)
}

func (w warmupMemory) Unstage(id int) (bool, error) { return w.svc.Manager().Unstage(id) }

func (w warmupMemory) Overrides(id int) []string { return w.svc.Manager().MemoryOverrides(id) }

func (w warmupMemory) PhysicalMB() (int64, bool) {
	r := serverinfo.Resources(nil, nil)
	if r.Memory.TotalBytes == nil || *r.Memory.TotalBytes <= 0 {
		return 0, false
	}
	return *r.Memory.TotalBytes >> 20, true
}

// MemoryStage stages (or reverts) the memory of the instances of a server: directly on this server, over the internal API on another one.
func (w warmupInstaller) MemoryStage(ctx context.Context, server string, req wire.MemoryStageRequest) (wire.MemoryStageResponse, error) {
	if server == w.self {
		return w.local.MemoryStage(ctx, req)
	}
	return w.members.MemoryStage(ctx, server, req)
}

// localMemory gives the local settings of this server the complete instances and their staged records (the profile change, phase 20).
type localMemory struct{ svc *cluster.Service }

func (l localMemory) InstanceIDs() []int {
	var out []int
	for _, li := range l.svc.LocalInstances() {
		if !li.Unfinished {
			out = append(out, li.ID)
		}
	}
	return out
}

func (l localMemory) Settings(id int) (instance.ManagedSettings, error) {
	return l.svc.Manager().Settings(id)
}

func (l localMemory) Stage(id int, st instance.MemoryState, taskID int64, revision string, now time.Time) error {
	return l.svc.Manager().Stage(id, st, taskID, revision, now)
}

func (l localMemory) Unstage(id int) (bool, error) { return l.svc.Manager().Unstage(id) }
