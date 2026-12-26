// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
)

// leaseDirName is the directory below the data directory that holds the grants,
// the fence marker and the cached topology.
const leaseDirName = "lease"

// watchdogBinary is the name of the watchdog program.
const watchdogBinary = "kingres-watchdog"

// startLeases starts the lease manager and the grantor, and registers the
// internal calls POST /lease/grant and GET /lease/state. Without an internal
// API or a managed instance there is nothing to protect and nothing starts.
func startLeases(d *haDeps) error {
	if !d.Svc.Enabled() || d.Cfg.InternalListen == "" {
		return nil
	}
	if err := checkWatchdog(func() string { return findWatchdog(d.Cfg.PGBinDir) }, d.Cfg.HA.AllowNoWatchdog, d.Log); err != nil {
		return err
	}
	leaseDir := filepath.Join(d.Cfg.DataDir, leaseDirName)
	clk := clock.Stepped{Base: clock.NewReal(), Offset: d.Fault.ClockOffset}
	grantor, err := lease.NewGrantor(clk, d.Cfg.HA.LeaseMargin, leaseDir)
	if err != nil {
		return fmt.Errorf("opening the lease grantor: %w", err)
	}
	// A call of its own client: the short bound of a lease round, not the ten
	// minutes of the membership client.
	pc := peerclient.New(peerclient.Config{Self: d.ServerHost, PKIDir: d.Svc.PKIDir(), Peers: d.Peers, Revoked: d.Svc.RevokedSerials,
		Timeout: d.Cfg.HA.LeaseDuration - d.Cfg.HA.LeaseMargin, Fault: d.Fault})
	d.OnCertificateInstalled(pc.ForgetAll)
	// The topology of any server reports the enforcement of a group as the server that runs its primary knows it (issue 81).
	d.Registry.SetPeerLeases(d.ServerHost, func(ctx context.Context, server string) ([]ha.LeaseInfo, error) {
		var out leaseState
		if err := pc.Do(ctx, server, http.MethodGet, "/lease/state", nil, &out); err != nil {
			return nil, err
		}
		return out.Leases, nil
	})
	wd := &watchdogs{d: d, leaseDir: leaseDir, byInstance: map[int]*watchdogRunner{}}
	d.Watchdogs = wd
	mgr, err := lease.New(lease.Config{
		Self: d.ServerHost, Clock: clk, Duration: d.Cfg.HA.LeaseDuration, Renew: d.Cfg.HA.LeaseRenew, Margin: d.Cfg.HA.LeaseMargin,
		Grantor: grantor, Voter: peerVoter{pc: pc, fault: d.Fault}, Source: catalogTopology{d: d},
		InstanceFor: func(g int32) (lease.Instance, bool) {
			li, ok := d.Svc.PrimaryOf(g)
			return localInstance{d.Svc, li.ID}, ok
		},
		// An instance that may serve a group and cannot be attributed to it is stopped by a fence of the group (F2-06).
		Unattributed: func(g int32) []lease.Instance {
			var out []lease.Instance
			for _, li := range d.Svc.Unattributed(g) {
				out = append(out, localInstance{d.Svc, li.ID})
			}
			return out
		},
		// Self-fencing is enforced only for a group that has a standby: with none,
		// nothing could be promoted, and stopping the only copy would only cost
		// availability. The standby manager answers from local knowledge.
		Enforced: func(g int32) bool { return d.Fault.ForceEnforce() || d.Registry.Standbys().HasStandby(g) },
		Dir:      leaseDir, WatchdogFileFor: wd.leaseFile, EnsureWatchdogFor: wd.ensure, Log: d.Log,
		// Before the lease of a held primary is asked for, the other servers confirm that the group did not move away (issue 120).
		Confirm: func(ctx context.Context, h lease.Hold) error {
			h.Term = roleTerm(d, h.Group)
			return lease.ConfirmPrimary(ctx, peerView{pc: pc, fault: d.Fault}, h)
		},
		Audit: func(ctx context.Context, action string, group int32, detail string) {
			d.Audit(ctx, audit.Event{Actor: "system", Source: "system", Action: action, ResourceType: "shardGroup", ResourceID: fmt.Sprint(group),
				Outcome: audit.OutcomeSuccess, Details: map[string]any{"detail": detail}})
		},
	})
	if err != nil {
		return err
	}
	d.Registry.SetLeases(mgr)
	startHeldAlerts(d, mgr, func(ctx context.Context, server string) ([]lease.HeldPrimary, error) {
		var out leaseState
		if err := pc.Do(ctx, server, http.MethodGet, "/lease/state", nil, &out); err != nil {
			return nil, err
		}
		return out.Held, nil
	})
	// The watchdog of a primary ends with its instance: a planned restart starts it again at once (lease.Manager.InstanceStarted).
	// The hook runs under the lifecycle lock of the instance: it takes no lock of the instance manager (it only reads roles, writes a file and starts a process)
	// and never starts, stops or restarts an instance.
	d.Svc.Manager().SetStartedHook(watchdogAfterStart(d.Svc.GateInfo, mgr.InstanceStarted, wd.running, watchdogRetryEvery, watchdogRetryFor))
	if d.Standby != nil {
		f := leaseConditions(d)
		d.Standby.leaseProbe.Store(&f)
		// The old primary of a group is turned into a standby only when this server proves, from what only it knows, that
		// nothing may run on it any more (design 6.2; internal/standby/oldprimary.go): it does not hold the lease of the
		// group and is not adopting it, and a marker of a hand-over, a fence or a wait is on disk. After it is a standby the
		// markers and the lease manager's memory of it are cleared.
		d.Standby.agent.FormerPrimary = formerPrimaryProof(mgr)
		d.Standby.agent.BecameStandby = func(group int32, id int) {
			leaseFile := ""
			if dir, err := d.Svc.Manager().Dir(id); err == nil {
				leaseFile = filepath.Join(dir, "lease.json")
			}
			if err := mgr.BecameStandby(group, leaseFile); err != nil {
				d.Log.Warn("clearing the markers of an old primary that became a standby", "group", group, "error", err)
			}
		}
	}
	if d.Ops != nil {
		// A stop or restart of an enforced primary is not run on a record that cannot be written (F2-09).
		d.Ops.EnforcedPrimary = func() bool {
			for _, li := range d.Svc.WritableInstances() {
				if d.Fault.ForceEnforce() || d.Registry.Standbys().HasStandby(li.Role.Group) {
					return true
				}
			}
			return false
		}
	}
	d.LeaseMgr = mgr

	d.Calls.Register("POST /lease/grant", func(_ context.Context, peer string, body []byte) (any, error) {
		if _, ok := d.Peers.Get(peer); !ok {
			return nil, &internalapi.CallError{Status: http.StatusForbidden, Code: "not_member", Message: "The caller is not a server of this cluster."}
		}
		var req lease.Request
		if err := json.Unmarshal(body, &req); err != nil || req.DurationMs <= 0 || req.DurationMs > int64(time.Minute/time.Millisecond) {
			return nil, &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: "A group and a duration of at most one minute are required."}
		}
		dur := time.Duration(req.DurationMs) * time.Millisecond
		var rep lease.Reply
		var err error
		switch {
		case req.Release:
			rep, err = grantor.Release(req.Group, peer)
		case req.TransferTo != "":
			if _, ok := d.Peers.Get(req.TransferTo); !ok {
				return nil, &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: "The server to hand the lease to is not a server of this cluster."}
			}
			rep, err = grantor.Transfer(req.Group, peer, req.TransferTo, dur)
		default:
			rep, err = grantor.Grant(req.Group, peer, dur, req.DryRun)
		}
		if err != nil {
			// The grant could not be recorded: it is not granted.
			d.Log.Error("recording a lease grant", "error", err)
			return nil, &internalapi.CallError{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "The grant could not be recorded."}
		}
		return rep, nil
	})
	d.Calls.Register("GET /lease/state", func(context.Context, string, []byte) (any, error) {
		return leaseState{Server: d.ServerHost, Grants: grantor.Snapshot(), Leases: mgr.Info(),
			DurationMs: d.Cfg.HA.LeaseDuration.Milliseconds(), MarginMs: grantor.Margin().Milliseconds(), Claims: localClaims(d, mgr, grantor.Snapshot()), View: mgr.View(), Members: mgr.Members(), Held: mgr.Held()}, nil
	})

	d.WG.Add(1)
	go func() { defer d.WG.Done(); mgr.Run(d.BG) }()
	d.WG.Add(1)
	go fenceStandbyPrimaries(d)
	return nil
}

// leaseState is the answer of GET /lease/state.
type leaseState struct {
	Server string         `json:"server"`
	Grants []lease.Entry  `json:"grants"`
	Leases []ha.LeaseInfo `json:"leases"`
	// DurationMs and MarginMs are the lease duration and the margin of the answering server: the
	// safety argument needs them equal on every server, so a failover compares them first.
	DurationMs int64 `json:"durationMs"`
	MarginMs   int64 `json:"marginMs"`
	// Claims are the groups whose primary the answering server runs or is taking over (claimedGroups). Never null from a server that knows
	// the field: a held old primary treats a missing list as an older version.
	Claims []lease.Claim `json:"claims"`
	// View is the answering server's cached catalog, Members the servers it lists.
	View    lease.View `json:"view"`
	Members []string   `json:"members,omitempty"`
	// Held are the primaries the server holds back: the leader raises the alert primaryHeldBack from it.
	Held []lease.HeldPrimary `json:"held,omitempty"`
}

// peerVoter asks another server's grantor over the internal API.
type peerVoter struct {
	pc    *peerclient.Client
	fault *fault.Hook
}

func (v peerVoter) Grant(ctx context.Context, server string, req lease.Request) (lease.Reply, error) {
	if v.fault.LeaseBlackout() {
		return lease.Reply{}, errors.New("fault: the lease requests of this process are blacked out")
	}
	if d := v.fault.GrantDelay(); d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	}
	var r lease.Reply
	err := v.pc.Do(ctx, server, http.MethodPost, "/lease/grant", req, &r)
	return r, err
}

// peerView asks another server what the confirmation of a held primary needs (lease.ClusterView). It reads GET /lease/state and not
// GET /failover/state: a held server is not the leader, and only that call answers every member.
type peerView struct {
	pc    *peerclient.Client
	fault *fault.Hook
}

func (v peerView) State(ctx context.Context, server string) (lease.PeerState, error) {
	if v.fault.LeaseBlackout() {
		return lease.PeerState{}, errors.New("fault: the lease requests of this process are blacked out")
	}
	var out leaseState
	if err := v.pc.Do(ctx, server, http.MethodGet, "/lease/state", nil, &out); err != nil {
		return lease.PeerState{}, err
	}
	return lease.PeerState{Grants: out.Grants, Claims: out.Claims, View: out.View, Members: out.Members}, nil
}

// roleTerm is the term of the role file of this server's primary of the group (lease.TermUnknown without one).
func roleTerm(d *haDeps, group int32) int64 {
	term := lease.TermUnknown
	for _, li := range d.Svc.LocalInstances() {
		if li.Role.Group == group && li.Role.Writable() {
			term = max(term, li.Role.Order())
		}
	}
	return term
}

// localClaims gathers what claimedGroups reads from this server.
func localClaims(d *haDeps, mgr *lease.Manager, grants []lease.Entry) []lease.Claim {
	roles := primaryRoles(d.Svc.LocalInstances(), d.Svc.Manager().StartsAsStandby)
	var adopted []int32
	for _, e := range grants {
		if a, _, _ := mgr.Adopted(e.Group); a != "" {
			adopted = append(adopted, e.Group)
		}
	}
	return claimedGroups(d.ServerHost, roles, d.Registry.Leases().Info(), adopted)
}

// primaryRoles are the role files that claim a primary. A role file that says primary over a directory that would start as a standby is left by
// a promotion that was given up (or is not finished, and then the adopted lease claims the group).
func primaryRoles(local []cluster.LocalInstance, startsAsStandby func(id int) bool) []instance.Role {
	var roles []instance.Role
	for _, li := range local {
		if li.Role.Writable() && !li.Unfinished && !startsAsStandby(li.ID) {
			roles = append(roles, li.Role)
		}
	}
	return roles
}

// claimedGroups are the groups whose primary a server runs or is taking over: the role files of the directories that would run as a primary (they
// are on disk, so a server that has just started answers as well), the adopted leases, and the leases of its own that it holds or lost. A claim that
// no role file backs has no term.
func claimedGroups(self string, roles []instance.Role, leases []ha.LeaseInfo, adopted []int32) []lease.Claim {
	terms := map[int32]int64{}
	unbacked := func(g int32) {
		if _, ok := terms[g]; !ok {
			terms[g] = lease.TermUnknown
		}
	}
	for _, r := range roles {
		if r.Role == instance.RolePrimary {
			terms[r.Group] = max(terms[r.Group], r.Order())
		}
	}
	for _, g := range adopted {
		unbacked(g)
	}
	for _, l := range leases {
		if l.Holder == self && (l.State == lease.StateHeld || l.State == lease.StateLost) {
			unbacked(l.Group)
		}
	}
	out := []lease.Claim{}
	for _, g := range slices.Sorted(maps.Keys(terms)) {
		out = append(out, lease.Claim{Group: g, Term: terms[g]})
	}
	return out
}

// localInstance is one primary instance of this server (the directory id is what the
// role files say serves the group).
type localInstance struct {
	svc *cluster.Service
	id  int
}

func (l localInstance) Running(ctx context.Context) (bool, error) {
	return l.svc.Manager().Running(ctx, l.id)
}
func (l localInstance) Start(ctx context.Context) error { return l.svc.Manager().Start(ctx, l.id) }
func (l localInstance) StopImmediate(ctx context.Context) error {
	return l.svc.Manager().StopImmediate(ctx, l.id)
}

// catalogTopology reads which group this server runs the primary of, and the
// servers of the cluster, from the local copy of the catalog. The majority is
// counted over every distinct host of kingres.node, active or not: a server that
// is down still counts as a member, which is what keeps two partitions from both
// having a majority. A server that is being added is not in the catalog until its
// registration step, and one that is being removed leaves it at the end; for
// the one-server step of a change the majorities of the old and the new set
// always intersect (the sets differ by one server).
type catalogTopology struct{ d *haDeps }

func (c catalogTopology) Topology(ctx context.Context) (lease.Topology, error) {
	if c.d.Node.State() != setup.Clustered {
		return lease.Topology{}, nil
	}
	catalog, err := readCatalogRows(ctx, c.d.Svc)
	if err != nil {
		return lease.Topology{}, err
	}
	hosts := map[string]bool{}
	for _, r := range catalog {
		hosts[r.Host] = true
	}
	// The role files follow the catalog (a directory made before they existed gets one, an instance whose
	// group was not known gets it), and the groups this server holds the lease of are the catalog's
	// primaries on a port of one of its primary instances.
	c.d.Svc.SyncRoles(c.d.ServerHost, catalog)
	if c.d.AfterRoles != nil {
		c.d.AfterRoles(ctx)
	}
	var groups []int32
	for _, r := range catalog {
		if r.Host != c.d.ServerHost || r.Role != "primary" {
			continue
		}
		for _, li := range c.d.Svc.WritableInstances() {
			if li.Port == r.Port {
				groups = append(groups, r.Group)
			}
		}
	}
	t := lease.Topology{Groups: groups}
	// The catalog term and the primaries, for the confirmation of a held primary. A read that fails leaves the cached view as it is.
	if term, terr := readCatalogTerm(ctx, c.d.Svc); terr == nil {
		t.Term, t.Primaries = term, map[int32]string{}
		for _, r := range catalog {
			if r.Role == "primary" {
				t.Primaries[r.Group] = r.Host
			}
		}
	}
	for h := range hosts {
		t.Members = append(t.Members, h)
	}
	sort.Strings(t.Members)
	sort.Slice(t.Groups, func(i, j int) bool { return t.Groups[i] < t.Groups[j] })
	return t, nil
}

// readCatalogTerm reads the catalog term from the local copy of the catalog.
func readCatalogTerm(ctx context.Context, svc *cluster.Service) (int64, error) {
	conn, err := svc.SystemConn(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var term int64
	if err := conn.QueryRow(ctx, `SELECT term FROM kingres.catalog_status`).Scan(&term); err != nil {
		return 0, err
	}
	return term, nil
}

// readCatalogRows reads every row of kingres.node from the local copy of the catalog.
func readCatalogRows(ctx context.Context, svc *cluster.Service) ([]cluster.CatalogRow, error) {
	conn, err := svc.SystemConn(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the catalog: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := conn.Query(ctx, `SELECT host, port, group_id, role FROM kingres.node`)
	if err != nil {
		return nil, fmt.Errorf("reading kingres.node: %w", err)
	}
	defer rows.Close()
	var catalog []cluster.CatalogRow
	for rows.Next() {
		var r cluster.CatalogRow
		if err := rows.Scan(&r.Host, &r.Port, &r.Group, &r.Role); err != nil {
			return nil, fmt.Errorf("reading kingres.node: %w", err)
		}
		catalog = append(catalog, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading kingres.node: %w", err)
	}
	return catalog, nil
}

// watchdogRunner starts the watchdog next to the instance. The watchdog is
// detached (its own session): it must outlive kingresd, and a signal to
// kingresd's process group must not reach it, because it exists for the case
// that kingresd is gone. Only one runs per instance (the program takes a lock).
type watchdogRunner struct {
	d        *haDeps
	leaseDir string
	instDir  string
	group    int32
	instance int

	mu     sync.Mutex
	exited chan struct{}
	warned bool
	proc   *os.Process
}

func (w *watchdogRunner) binary() string { return findWatchdog(w.d.Cfg.PGBinDir) }

// findWatchdog is the path of the watchdog program: in the PostgreSQL program directory or next to this executable; empty when it is in neither.
func findWatchdog(pgBinDir string) string {
	var dirs []string
	if pgBinDir != "" {
		dirs = append(dirs, pgBinDir)
	}
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
	}
	for _, dir := range dirs {
		p := filepath.Join(dir, watchdogBinary)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

func (w *watchdogRunner) ensure() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.exited == nil && lease.LockHeld(filepath.Join(w.leaseDir, "watchdog."+strconv.Itoa(w.instance)+".lock")) {
		return // a watchdog of an earlier kingresd still runs: another one would only start and end at once (F2-13)
	}
	if w.exited != nil {
		select {
		case <-w.exited:
		default:
			return // our own watchdog still runs
		}
	}
	bin := w.binary()
	binDir, found, err := cluster.ResolveBinDir(w.d.Cfg.PGBinDir)
	if bin == "" || err != nil || !found {
		if !w.warned {
			w.warned = true
			w.d.Log.Warn("the lease watchdog program was not found: a hung or dead kingresd cannot be covered", "program", watchdogBinary)
		}
		return
	}
	logf, err := os.OpenFile(filepath.Join(w.leaseDir, "watchdog.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		w.d.Log.Warn("opening the watchdog log", "error", err)
		return
	}
	cmd := exec.CommandContext(context.Background(), bin, //nolint:gosec // our own program, arguments are paths of this server
		"-lease-file", filepath.Join(w.instDir, "lease.json"), "-data", filepath.Join(w.instDir, "pgdata"),
		"-pg-ctl", filepath.Join(binDir, "pg_ctl"), "-marker", lease.FencedPath(w.leaseDir, w.group),
		"-lock", filepath.Join(w.leaseDir, "watchdog."+strconv.Itoa(w.instance)+".lock"), "-standdown", lease.StandDownPath(w.leaseDir, w.instance))
	cmd.Stdout, cmd.Stderr = logf, logf
	detach(cmd)
	if err := cmd.Start(); err != nil {
		_ = logf.Close()
		w.d.Log.Warn("starting the lease watchdog", "error", err)
		return
	}
	exited := make(chan struct{})
	w.exited = exited
	w.proc = cmd.Process
	go func() { _ = cmd.Wait(); _ = logf.Close(); close(exited) }()
}

// watchdogs keeps one watchdog per primary instance of this server: each has its own
// lease file, its own fence marker (the marker of its group), its own lock and its own
// stand-down file, so that the lease of one group never stops or releases the
// instance of another.
type watchdogs struct {
	d          *haDeps
	leaseDir   string
	mu         sync.Mutex
	byInstance map[int]*watchdogRunner
}

// leaseFile is the file the watchdog of the group's primary instance reads; empty when this server
// runs no primary of the group.
func (w *watchdogs) leaseFile(group int32) string {
	li, ok := w.d.Svc.PrimaryOf(group)
	if !ok {
		return ""
	}
	dir, err := w.d.Svc.Manager().Dir(li.ID)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "lease.json")
}

// running says whether a watchdog of the primary instance of the group runs on this server, whoever started it: its lock
// is held (F2-13).
func (w *watchdogs) running(group int32) bool {
	li, ok := w.d.Svc.PrimaryOf(group)
	if !ok {
		return false
	}
	return lease.LockHeld(filepath.Join(w.leaseDir, "watchdog."+strconv.Itoa(li.ID)+".lock"))
}

func (w *watchdogs) ensure(group int32) {
	li, ok := w.d.Svc.PrimaryOf(group)
	if !ok {
		return
	}
	dir, err := w.d.Svc.Manager().Dir(li.ID)
	if err != nil {
		return
	}
	w.mu.Lock()
	r := w.byInstance[li.ID]
	if r != nil && r.group != group {
		r.kill()
	}
	if r == nil || r.group != group {
		r = &watchdogRunner{d: w.d, leaseDir: w.leaseDir, instDir: dir, group: group, instance: li.ID}
		w.byInstance[li.ID] = r
	}
	w.mu.Unlock()
	r.ensure()
}

// kill ends the watchdog process this runner started, and waits a little for its lock to be released. It is for a
// watchdog that was started for another group than the instance serves now: its fence marker is the old group's, so
// it would write the wrong marker (FO-16). The new runner then starts one with the right marker.
func (w *watchdogRunner) kill() {
	w.mu.Lock()
	proc, exited := w.proc, w.exited
	w.mu.Unlock()
	if proc == nil || exited == nil {
		return
	}
	_ = proc.Kill()
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
	}
}

// leaseConditions are the conditions the lease manager of this server raises through the monitor:
//   - oldPrimaryNotStopped: a primary whose fence could not stop it (the stop is repeated every lease.FenceRetry, F2-05);
//   - oldPrimaryRunning: an instance that runs as a primary (its role file says primary, it takes writes) on a port the
//     catalog calls a standby, while this server does not hold the lease of the group (design 6.1: the marker logic
//     failed, or an operator removed it). The same condition must hold for two rounds in a row, so that the moments
//     between a promotion and the catalog that follows it raise nothing.
//
// A kind is evaluated only while something is raised or was raised, so that it is cleared when its cause is gone and is
// not cleared under the failover task's own alert of the same kind on a server that never had the condition.
func leaseConditions(d *haDeps) func(ctx context.Context, now time.Time) ([]monitor.Condition, map[string]bool) {
	var raisedStop, raisedRun bool
	seen := map[int32]int{}
	return func(ctx context.Context, _ time.Time) ([]monitor.Condition, map[string]bool) {
		if d.LeaseMgr == nil {
			return nil, nil
		}
		evaluated := map[string]bool{}
		var conds []monitor.Condition
		for _, g := range d.LeaseMgr.FenceFailures() {
			conds = append(conds, monitor.Condition{Kind: "oldPrimaryNotStopped", Severity: "critical", Subject: fmt.Sprintf("server:%s|group:%d", d.ServerHost, g),
				Message: fmt.Sprintf("The primary of shard group %d on %s could not be stopped after its lease was lost; the stop is tried again every few seconds.", g, d.ServerHost)})
		}
		if len(conds) > 0 || raisedStop {
			evaluated["oldPrimaryNotStopped"] = true
		}
		raisedStop = len(conds) > 0
		running := runningStandbyPrimaries(ctx, d)
		next := map[int32]int{}
		var runConds []monitor.Condition
		for _, g := range running {
			next[g] = seen[g] + 1
			if next[g] >= 2 {
				runConds = append(runConds, monitor.Condition{Kind: "oldPrimaryRunning", Severity: "critical", Subject: fmt.Sprintf("server:%s|group:%d", d.ServerHost, g),
					Message: fmt.Sprintf("An instance of %s runs as a primary of shard group %d, which the catalog calls a standby, and this server does not hold the lease of the group.", d.ServerHost, g)})
			}
		}
		seen = next
		if len(runConds) > 0 || raisedRun {
			evaluated["oldPrimaryRunning"] = true
		}
		raisedRun = len(runConds) > 0
		conds = append(conds, runConds...)
		if len(evaluated) == 0 {
			return nil, nil
		}
		return conds, evaluated
	}
}

// runningStandbyPrimaries lists the groups of the instances of this server that run as primaries (their role file says
// so) on a port the catalog gives to a standby node, and whose lease this server does not hold.
func runningStandbyPrimaries(ctx context.Context, d *haDeps) []int32 {
	var candidates []cluster.LocalInstance
	for _, li := range d.Svc.WritableInstances() {
		if up, err := d.Svc.Manager().Running(ctx, li.ID); err == nil && up && li.Role.Group >= 0 && !d.Registry.Leases().Holds(li.Role.Group) {
			candidates = append(candidates, li)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	conn, err := d.Svc.SystemConn(ctx)
	if err != nil {
		return nil
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := conn.Query(ctx, `SELECT port, role FROM kingres.node WHERE host = $1`, d.ServerHost)
	if err != nil {
		return nil
	}
	defer rows.Close()
	role := map[int]string{}
	for rows.Next() {
		var port int
		var r string
		if rows.Scan(&port, &r) == nil {
			role[port] = r
		}
	}
	var out []int32
	for _, li := range candidates {
		if role[li.Port] == "standby" {
			out = append(out, li.Role.Group)
		}
	}
	return out
}

// fenceStandbyPrimaries stops an instance that runs as a primary (its role file says so) on a port that the catalog calls a
// standby, while this server does not hold the lease of its group: the old primary of a failover whose server had no
// working kingresd and no watchdog when the failover ran (design 6.1, test T11c), or a promoted instance whose kingresd
// restarted before the catalog followed. The lease manager judges only the groups the catalog names this server the
// primary of, so nothing else would stop it. The same reading must hold twice in a row (two seconds apart) before the
// instance is fenced, and a lease that this server holds, or is adopting, protects it.
func fenceStandbyPrimaries(d *haDeps) {
	defer d.WG.Done()
	seen := map[int32]int{}
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-d.BG.Done():
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(d.BG, 30*time.Second)
		next := map[int32]int{}
		for _, g := range runningStandbyPrimaries(ctx, d) {
			next[g] = seen[g] + 1
			if _, _, adopted := d.LeaseMgr.Adopted(g); adopted || next[g] < 2 {
				continue
			}
			d.Log.Error("an instance runs as the primary of a shard group that the catalog calls a standby, and this server does not hold the lease of the group: it is fenced", "group", g)
			if err := d.LeaseMgr.Fence(ctx, g); err != nil {
				d.Log.Error("fencing an old primary that runs", "group", g, "error", err)
			}
		}
		seen = next
		cancel()
	}
}

// formerPrimaryProof is what the lease manager of this server can say before the directory of a former primary is
// rebuilt as a standby: this server does not hold the lease of the group and is not adopting it, and a marker of a
// hand-over, a fence or a wait is on disk (the primary was told not to run, by the product).
func formerPrimaryProof(mgr *lease.Manager) func(group int32) error {
	return func(group int32) error {
		if mgr.Holds(group) {
			return errors.New("this server holds the lease of the group")
		}
		if _, _, adopted := mgr.Adopted(group); adopted {
			return errors.New("this server is adopting the lease of the group")
		}
		if !mgr.HeldBack(group) {
			return errors.New("nothing on disk says that the primary of the group was fenced, handed over or kept waiting for the lease")
		}
		return nil
	}
}

// checkWatchdog refuses to start a server that runs the lease protocol without the watchdog program (phase 5 review L1). The lease code of kingresd stops a primary
// whose lease is lost, but only the watchdog stops one when kingresd hangs or is gone, and without it a missing program was only a warning at the first use. The
// setting allow-no-watchdog (tests, development) lets the server start with the warning.
func checkWatchdog(find func() string, allowMissing bool, log *slog.Logger) error {
	if find() != "" {
		return nil
	}
	if allowMissing {
		log.Warn("the lease watchdog program was not found and allow-no-watchdog is set: a hung or dead kingresd cannot be covered", "program", watchdogBinary)
		return nil
	}
	return fmt.Errorf("the lease watchdog program %s was not found (looked in pg-bin-dir and next to kingresd): without it a primary whose lease is lost keeps running when kingresd hangs or is gone; install the program next to kingresd, or set allow-no-watchdog for a test or development machine", watchdogBinary)
}

// How long, and how often, the hook of a start asks again for a watchdog that is not running: the watchdog that ended with the instance may still hold its lock
// for one poll of its own (250 ms) when the instance was already back.
const (
	watchdogRetryEvery = 100 * time.Millisecond
	watchdogRetryFor   = 3 * time.Second
)

// watchdogAfterStart is the hook the instance manager calls after it started an instance (instance.Manager.SetStartedHook). It acts only for a primary with a
// known group (a standby is not covered by a lease, and an instance whose group is unknown cannot be attributed): start asks the lease manager to start the
// watchdog now. When none runs afterwards (the old one still holds its lock while it ends, and starts nothing in its place), a goroutine asks again every
// `every` until one runs or `limit` has passed; start checks the lease each time, so a lease lost meanwhile starts nothing.
func watchdogAfterStart(gateInfo func(id int) (int32, bool), start func(group int32), running func(group int32) bool, every, limit time.Duration) func(id int) {
	return func(id int) {
		g, primary := gateInfo(id)
		if !primary || g == instance.GroupUnknown {
			return
		}
		start(g)
		if running(g) {
			return
		}
		go func() {
			deadline := time.Now().Add(limit)
			for time.Now().Before(deadline) {
				time.Sleep(every)
				if running(g) {
					return
				}
				start(g)
			}
		}()
	}
}
