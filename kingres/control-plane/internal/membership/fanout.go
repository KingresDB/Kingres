// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"encoding/json"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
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

// Register registers a server in a sharded database, under the group that the system catalog gives its primary (registerMirrored).
func (m *Manager) Register(ctx context.Context, db string, s ops.OtherServer) error {
	return m.registerMirrored(ctx, db, s.ID, s.PGPort)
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

// StorageReport asks a server for the storage report of each instance it runs (the internal call POST /storage/report, phase 23).
func (m *Manager) StorageReport(ctx context.Context, server, database string) ([]clonesnap.InstanceStorage, error) {
	var res clonesnap.StorageReport
	if err := m.do(ctx, server, "POST", "/storage/report", clonesnap.StorageReportRequest{Database: database}, &res); err != nil {
		return nil, err
	}
	return res.Instances, nil
}

var _ ops.StorageReporter = (*Manager)(nil)

// LoginWait asks a server for the longest authentication_timeout of the instances it runs (the internal call POST /door/logins).
func (m *Manager) LoginWait(ctx context.Context, server string) (int, error) {
	var res ops.LoginWaitResult
	if err := m.do(ctx, server, "POST", "/door/logins", wire.Empty{}, &res); err != nil {
		return 0, err
	}
	return res.Seconds, nil
}

var _ ops.LoginWaitReporter = (*Manager)(nil)

// CloneStep makes the internal call POST /clone/step on a server: one operation of the quiet state of a database on one named instance (phase 23). The fence header of the
// task run comes from the context (the engine puts it there for every step).
func (m *Manager) CloneStep(ctx context.Context, server string, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	var res clonesnap.StepResult
	if err := m.do(ctx, server, "POST", "/clone/step", req, &res); err != nil {
		return clonesnap.StepResult{}, err
	}
	return res, nil
}

var _ ops.CloneStepper = (*Manager)(nil)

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

// Manager reads the change data capture report of another server (the internal call POST /host/cdc).
var _ ops.CdcHostReader = (*Manager)(nil)

// CdcHost asks a server for its report of what it can run for change data capture.
func (m *Manager) CdcHost(ctx context.Context, server string) (api.CdcServer, error) {
	var res api.CdcServer
	err := m.do(ctx, server, "POST", "/host/cdc", wire.Empty{}, &res)
	return res, err
}
