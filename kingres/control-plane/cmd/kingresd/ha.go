// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fwdproof"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/leader"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peers"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/supervise"
)

// haDeps is what the features of high availability need from main. Each feature
// has one start function in its own file (ha_liveness.go, ha_leases.go,
// ha_standby.go, ha_proxy.go); startHA calls them in dependency order. A feature
// that has nothing to do (no internal API, no managed instance) returns nil
// without starting anything.
type haDeps struct {
	Cfg        config.Config
	Log        *slog.Logger
	Svc        *cluster.Service
	Node       *setup.Manager
	ServerHost string
	// PC calls the other servers (nil without an internal API).
	PC      *peerclient.Client
	Peers   *peers.Directory
	Leaders *leader.Resolver
	Members *membership.Manager
	Ops     *ops.Ops
	Ring    *monitor.Ring
	// Registry connects the features to each other and to the store.
	Registry *ha.Registry
	// OnCertificateInstalled registers a function run after this server's certificate
	// was replaced (drop cached connections that were opened with the old one).
	OnCertificateInstalled func(func())
	// AfterRoles runs after the role files were brought in line with the catalog (the archive of an instance that waited for its group is completed there).
	AfterRoles func(ctx context.Context)
	// LastLeader remembers the leader the catalog named last.
	LastLeader *leaderMemory
	// LostIdentityCheck verifies the proof of an operator's declaration that a server is lost against the cached keys of the administrators (nil: refused). It reads nothing from the local instance, which is stopped while the primary of the map group is held back.
	LostIdentityCheck func(ctx context.Context, kind fwdproof.Kind, peer string, req internalapi.ForwardRequest) error
	// IdentityCheck verifies the proof of an operator's session that a member sends with a request it forwards (nil: nothing can be proven and such a request is refused).
	IdentityCheck func(ctx context.Context, kind fwdproof.Kind, peer string, req internalapi.ForwardRequest) error
	// Fault is the fault-injection hook of the tests (nil in production); a feature
	// that makes its own peer client passes it on in peerclient.Config.
	Fault *fault.Hook
	// Calls is where a feature registers the internal calls it answers.
	Calls *callTable
	// Audit appends an event to the audit log of this server (every state-changing
	// operation of a feature is audited through it).
	Audit func(ctx context.Context, ev audit.Event)
	// Standby is the standby machinery (nil without an internal API).
	Standby *standbyParts
	// LeaseMgr is the lease manager (nil until startLeases ran); EntryDestination says where the
	// client entry point sends a new connection now (nil without an entry point).
	LeaseMgr *lease.Manager
	// MapFailover is the server's part of the failover of the map group (nil without an internal API).
	MapFailover *mapFailover
	// Watchdogs are the watchdogs of the primary instances of this server (nil until startLeases ran).
	// Supervisor starts a primary instance again after its postmaster crashed (nil until startSupervisor ran).
	Supervisor *supervise.Supervisor
	// UnavailablePrimaries lists the groups whose primary does not accept connections (the store of this server; nil without one).
	UnavailablePrimaries func(ctx context.Context) ([]int32, error)
	Watchdogs            *watchdogs
	EntryDestination     func(ctx context.Context) string
	// BG is the context of background work; background goroutines are added to WG
	// and must end when BG ends.
	BG context.Context
	WG *sync.WaitGroup
}

// startHA starts the features of high availability in dependency order:
// liveness first (leases and standbys read it), then leases, standbys and the
// client entry point.
func startHA(d *haDeps) error {
	for _, f := range []func(*haDeps) error{startLiveness, startLeases, startRoleSync, startSupervisor, startGroupAlerts, startStandbys, startClientProxy, startFailoverCalls} {
		if err := f(d); err != nil {
			return err
		}
	}
	return nil
}

// hookList is a list of functions run when this server's certificate was
// replaced: a feature that keeps its own peer client registers its ForgetAll here.
type hookList struct {
	mu sync.Mutex
	fs []func()
}

func (h *hookList) add(f func()) { h.mu.Lock(); h.fs = append(h.fs, f); h.mu.Unlock() }

func (h *hookList) run() {
	h.mu.Lock()
	fs := append([]func(){}, h.fs...)
	h.mu.Unlock()
	for _, f := range fs {
		f()
	}
}
