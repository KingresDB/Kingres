// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/standby"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walmove"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walserver"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The WAL root of this server (phase 20, design section 17): the server side of the internal calls, the local recovery of an interrupted move, and the two
// alerts that every server raises from its own files (walMoveIncomplete, walDirectoryUnrecognised).

func newWalServer(svc *cluster.Service, serverHost string, log *slog.Logger, fh *fault.Hook) *walserver.Server {
	return &walserver.Server{Local: walcheck.NewLocal(), Manager: svc.Manager, ServerID: serverHost, Log: log, Fault: fh.WalMovePoint,
		Conn: func(ctx context.Context, id int) (*pgx.Conn, error) { return svc.InstanceConn(ctx, id, "postgres") }}
}

// walMoveSync is the call POST /standby/move-sync of the leader: on this server the agent answers directly, on another one over the internal API.
type walMoveSync struct {
	self   string
	agent  *standby.Agent
	client *peerclient.Client
}

func (w walMoveSync) MoveSync(ctx context.Context, primaryServer string, req wire.WalSyncRequest) (wire.WalSyncAnswer, error) {
	if primaryServer == w.self {
		if w.agent == nil {
			return wire.WalSyncAnswer{}, fmt.Errorf("this server has no standby agent")
		}
		return w.agent.MoveSync(req), nil
	}
	var out wire.WalSyncAnswer
	err := w.client.Do(ctx, primaryServer, "POST", "/standby/move-sync", req, &out)
	return out, err
}

// walRemote is the WAL root of a server: asked directly on this server, over the internal API on another one.
type walRemote struct {
	self    string
	local   *walserver.Server
	members *membership.Manager
}

func (w walRemote) WalCheck(ctx context.Context, server string, req wire.WalCheckRequest) (wire.WalCheckResponse, error) {
	if server == w.self {
		return w.local.WalCheck(ctx, req), nil
	}
	return w.members.WalCheck(ctx, server, req)
}

func (w walRemote) WalPrepare(ctx context.Context, server string, req wire.WalPrepareRequest) (wire.WalPrepareResponse, error) {
	if server == w.self {
		return w.local.WalPrepare(ctx, req)
	}
	return w.members.WalPrepare(ctx, server, req)
}

func (w walRemote) WalMove(ctx context.Context, server string, req wire.WalMoveRequest) (wire.WalMoveResponse, error) {
	if server == w.self {
		return w.local.WalMove(ctx, req)
	}
	return w.members.WalMove(ctx, server, req)
}

func (w walRemote) WalState(ctx context.Context, server string, req wire.WalMoveRequest) (wire.WalMoveResponse, error) {
	if req.Phase != wire.WalMoveInspect && req.Phase != wire.WalMoveStatus {
		return wire.WalMoveResponse{}, fmt.Errorf("the phase %q is not a read", req.Phase)
	}
	if server == w.self {
		return w.local.WalMove(ctx, req)
	}
	return w.members.WalState(ctx, server, req)
}

// walAudit keeps the local recoveries until the audit log can be written (the system database may not be reachable at the start of the service) and
// writes the event walMoveLocalRecovery for each.
type walAudit struct {
	mu      sync.Mutex
	pending []walserver.Recovered
	emit    func(ctx context.Context, ev audit.Event)
	host    string
}

func (a *walAudit) add(r []walserver.Recovered) {
	a.mu.Lock()
	a.pending = append(a.pending, r...)
	a.mu.Unlock()
}

// flush writes the pending events; emit logs a failure itself, so an event written while the log cannot be reached is lost, and the log of the service has it.
func (a *walAudit) flush(ctx context.Context) {
	a.mu.Lock()
	list := a.pending
	a.pending = nil
	a.mu.Unlock()
	if a.emit == nil {
		return
	}
	for _, r := range list {
		outcome := audit.OutcomeSuccess
		d := map[string]any{"instanceId": r.Instance, "taskId": r.Task, "outcome": string(r.Outcome)}
		if r.Err != nil {
			outcome = audit.OutcomeFailure
			d["error"] = r.Err.Error()
		}
		a.emit(ctx, audit.Event{Actor: "system", Source: "system", Action: "walMoveLocalRecovery", ResourceType: "server", ResourceID: a.host, Outcome: outcome, Details: d})
	}
}

// runWalSweep runs the local recovery during operation every 30 seconds and flushes the audit events.
func runWalSweep(ctx context.Context, srv *walserver.Server, a *walAudit) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.add(srv.Sweep(ctx))
			a.flush(ctx)
		}
	}
}

// walProbe raises walMoveIncomplete for an instance whose move the local recovery could not end by itself (it needs an operator) or whose state file
// is unreadable, and walDirectoryUnrecognised for an instance whose start the check of the WAL directory refused. Both are about this server and clear by
// themselves when the state is gone. Neither is behind the switches of Warm-up.
func walProbe(srv *walserver.Server, host string) func(context.Context, time.Time) ([]monitor.Condition, map[string]bool) {
	return func(_ context.Context, _ time.Time) ([]monitor.Condition, map[string]bool) {
		m := srv.Manager()
		if m == nil {
			return nil, nil
		}
		kinds := map[string]bool{"walMoveIncomplete": true, "walDirectoryUnrecognised": true}
		var conds []monitor.Condition
		for _, id := range m.IDs() {
			st, ok, err := m.MoveState(id)
			switch {
			case err != nil:
				conds = append(conds, monitor.Condition{Kind: "walMoveIncomplete", Severity: "critical", Subject: fmt.Sprintf("server:%s|instance:%d", host, id),
					Message: fmt.Sprintf("The state file of the move of the WAL of instance %d on server %s cannot be read; the instance is not touched until an operator looks at it.", id, host)})
			case ok && st.Phase != walmove.Done && st.Ended == "" && srv.Idle(id):
				conds = append(conds, monitor.Condition{Kind: "walMoveIncomplete", Severity: "warning", Subject: fmt.Sprintf("server:%s|instance:%d", host, id),
					Message: fmt.Sprintf("The move of the WAL of instance %d on server %s stopped in the phase %s and no call of the cluster has come; the local recovery will end it.", id, host, st.Phase)})
			}
		}
		refused := m.WalRefused()
		ids := make([]int, 0, len(refused))
		for id := range refused {
			ids = append(ids, id)
		}
		sort.Ints(ids)
		for _, id := range ids {
			conds = append(conds, monitor.Condition{Kind: "walDirectoryUnrecognised", Severity: "critical", Subject: fmt.Sprintf("server:%s|instance:%d", host, id),
				Message: fmt.Sprintf("Instance %d on server %s is not started: %s.", id, host, refused[id])})
		}
		return conds, kinds
	}
}

// walProbes is the probe of the WAL root as a list (none when this server manages no instance).
func walProbes(srv *walserver.Server, o *ops.Ops, host string) []func(context.Context, time.Time) ([]monitor.Condition, map[string]bool) {
	if srv == nil {
		return nil
	}
	return []func(context.Context, time.Time) ([]monitor.Condition, map[string]bool){walProbe(srv, host), walDiskProbe(o, host)}
}

// walDiskProbe is the disk report purpose "wal" (phase 20, design section 17): for a server whose instances keep their WAL below the root, the alert
// diskSpaceLow compares the bytes left on the WAL device with the computed need of the size check (the allowance of other features included), not the
// percentage of a data disk. It is the parent alert of a full WAL device: the alerts of later phases about the same device name it as their cause. The
// subject is server:<host>|wal, so it never clears the alert of the data disk.
func walDiskProbe(o *ops.Ops, host string) func(context.Context, time.Time) ([]monitor.Condition, map[string]bool) {
	return func(ctx context.Context, _ time.Time) ([]monitor.Condition, map[string]bool) {
		if o == nil {
			return nil, nil
		}
		free, instances, standbys, ok := o.WalDeviceFacts(ctx, host)
		if !ok {
			return nil, nil
		}
		in := make([]walcheck.InstanceNeed, instances)
		for i := range in {
			in[i] = walcheck.InstanceNeed{MaxWalSizeBytes: 1 << 30}
			if i < standbys {
				in[i].Standbys = 1
			}
		}
		extra, err := o.WalAllowanceBytes(ctx, host)
		if err != nil {
			return nil, nil // the term of the live transfers was not read: the alert is neither raised nor cleared
		}
		need := walcheck.NeedBytes(in, config.DefaultHA().SlotLimitBytes, o.WalAllowanceFunc(ctx)) + extra
		kinds := map[string]bool{"diskSpaceLow": true}
		if free >= need {
			return nil, kinds
		}
		return []monitor.Condition{{Kind: "diskSpaceLow", Severity: "critical", Subject: "server:" + host + "|wal",
			Message: fmt.Sprintf("The WAL device of server %s has %d MiB free and its %d instance(s) need %d MiB (the size check of the WAL root).", host, free>>20, instances, need>>20)}}, kinds
	}
}
