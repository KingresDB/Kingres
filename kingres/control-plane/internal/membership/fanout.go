// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"encoding/json"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// Manager implements ops.Fanout: it reaches the other servers of the cluster.
var _ ops.Fanout = (*Manager)(nil)

// Others returns the other active servers.
func (m *Manager) Others(ctx context.Context) ([]ops.OtherServer, error) {
	rows, err := m.listServers(ctx)
	if err != nil {
		return nil, err
	}
	var out []ops.OtherServer
	for _, r := range rows {
		if r.ID != m.Self && r.Status == StatusActive {
			out = append(out, ops.OtherServer{ID: r.ID, PGPort: r.PGPort})
		}
	}
	return out, nil
}

// Apply runs a cluster-wide operation on a server.
func (m *Manager) Apply(ctx context.Context, server, kind string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return m.do(ctx, server, "POST", "/apply", wire.ApplyRequest{Kind: kind, Params: raw}, nil)
}

// Register registers a server in a sharded database.
func (m *Manager) Register(ctx context.Context, db string, s ops.OtherServer) error {
	return m.registerNode(ctx, db, s.ID, s.PGPort)
}

// Manager reads from another server with the internal call exec (leader only; the callers are leader operations).
var _ ops.RemoteQuerier = (*Manager)(nil)

// Query runs a read-only statement on a local database of another server and returns its rows.
func (m *Manager) Query(ctx context.Context, server, db, sql string) ([][]any, error) {
	var res internalapi.ExecResult
	if err := m.do(ctx, server, "POST", "/exec", internalapi.ExecRequest{Database: db, SQL: sql}, &res); err != nil {
		return nil, err
	}
	return res.Rows, nil
}

// Manager reads another server for the adoption of a database (the internal call POST /database/inspect, leader only).
var _ ops.DatabaseInspector = (*Manager)(nil)

// InspectDatabase asks a server about one database: the facts of the preflight of an adoption. It changes nothing there.
func (m *Manager) InspectDatabase(ctx context.Context, server string, req ops.DatabaseInspectRequest) (ops.DatabaseInspection, error) {
	var res ops.DatabaseInspection
	err := m.do(ctx, server, "POST", "/database/inspect", req, &res)
	return res, err
}

// Manager reads the package state of another server (the internal call POST /host/facts).
var _ ops.HostFactsReader = (*Manager)(nil)

// HostFacts asks a server for its package state.
func (m *Manager) HostFacts(ctx context.Context, server string) (api.ServerPackageState, error) {
	var res api.ServerPackageState
	err := m.do(ctx, server, "POST", "/host/facts", wire.Empty{}, &res)
	return res, err
}

// Manager reads the instances of another server for the preload list (the internal call POST /preload/instances).
var _ ops.PreloadInstanceReader = (*Manager)(nil)

// PreloadInstances asks a server for each of its instances: the role, whether it runs, the list in its file and the list it runs.
func (m *Manager) PreloadInstances(ctx context.Context, server string) ([]ops.PreloadInstance, error) {
	var res ops.PreloadInstances
	if err := m.do(ctx, server, "POST", "/preload/instances", wire.Empty{}, &res); err != nil {
		return nil, err
	}
	return res.Instances, nil
}
