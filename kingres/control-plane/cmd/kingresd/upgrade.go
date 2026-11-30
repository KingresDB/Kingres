// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/githubrel"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/leader"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/serverinfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradebackend"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// The upgrade of a cluster from the console (phase 19) in kingresd: the store of release files, the agent that answers the internal calls of the leader over the root helper,
// and on a server with the internal API the service, the Cluster and the Fetcher of the task kinds, and the job of the manager leader. A server without the internal API (a single
// server) and a platform without Unix sockets keep the backend that answers that it is not built (clusterupgrade.Unavailable).
//
// A helper that is not installed is not a reason to leave the feature out at start: the helper can be installed while kingresd runs, and the preflight names every server that has
// none (P2). The status call reports "no helper" when the socket does not answer.

// upgradeDir is where the store of release files lives on every server.
const upgradeDir = "upgrade"

// upgradeTick is how often the manager leader runs the scheduled check, the fetch and the janitor (the settings decide whether the first two do anything).
const upgradeTick = time.Minute

type upgradeParts struct {
	svc     *upgradesvc.Service
	cluster *upgradebackend.Cluster
	fetch   *upgradebackend.Fetcher
	agent   *upgradepeer.Agent
	db      *lateDB
	self    string
	leaders *leader.Resolver
	log     *slog.Logger
}

var errUpgradeDBNotReady = errors.New("the system database of the upgrade is not ready yet")

// lateDB is the system database of the repository: the task engine opens its connection after the services are built, so the repository is given the connection when the engine
// starts. Until then every call answers an error and nothing is lost.
type lateDB struct {
	mu sync.RWMutex
	db upgradesvc.DB
}

func (l *lateDB) set(db upgradesvc.DB) { l.mu.Lock(); l.db = db; l.mu.Unlock() }
func (l *lateDB) get() upgradesvc.DB   { l.mu.RLock(); defer l.mu.RUnlock(); return l.db }

func (l *lateDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if db := l.get(); db != nil {
		return db.Exec(ctx, sql, args...)
	}
	return pgconn.CommandTag{}, errUpgradeDBNotReady
}

func (l *lateDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if db := l.get(); db != nil {
		return db.Query(ctx, sql, args...)
	}
	return nil, errUpgradeDBNotReady
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

func (l *lateDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if db := l.get(); db != nil {
		return db.QueryRow(ctx, sql, args...)
	}
	return errRow{errUpgradeDBNotReady}
}

// ---- the tasks

type upgradeTasks struct {
	o  *ops.Ops
	db *lateDB
}

func (t upgradeTasks) engine() (*task.Engine, error) {
	if e := t.o.Engine(); e != nil {
		return e, nil
	}
	return nil, errUpgradeDBNotReady
}

func (t upgradeTasks) Start(ctx context.Context, kind, subjType, subjID string, input any, actor string) (task.Task, error) {
	return t.o.StartTask(ctx, kind, subjType, subjID, input, actor)
}

func (t upgradeTasks) Get(ctx context.Context, id int64) (task.Task, error) {
	e, err := t.engine()
	if err != nil {
		return task.Task{}, err
	}
	return e.Get(ctx, id)
}

func (t upgradeTasks) Resume(ctx context.Context, id int64) error {
	e, err := t.engine()
	if err != nil {
		return err
	}
	return e.Resume(ctx, id)
}

func (t upgradeTasks) Cancel(ctx context.Context, id int64) error {
	e, err := t.engine()
	if err != nil {
		return err
	}
	return e.Cancel(ctx, id)
}

// Unfinished returns the newest unfinished task of the kind, nil when there is none.
func (t upgradeTasks) Unfinished(ctx context.Context, kind string) (*task.Task, error) {
	var id int64
	err := t.db.QueryRow(ctx, `SELECT id FROM kingres_cp.task WHERE kind = $1 AND state IN ('pending', 'running', 'paused') ORDER BY id DESC LIMIT 1`, kind).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	got, err := t.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return &got, nil
}

// ---- the members

// upgradeMembers reads the servers of the cluster: this one and the active others, each asked for its version over the internal API.
type upgradeMembers struct {
	m       *membership.Manager
	leaders *leader.Resolver
	self    string
	version string
}

func (u upgradeMembers) Servers(ctx context.Context) ([]upgradebackend.Member, error) {
	others, err := u.m.Others(ctx)
	if err != nil {
		return nil, err
	}
	out := []upgradebackend.Member{{ID: u.self, Name: u.self, Version: u.version, Reachable: true}}
	res := make([]upgradebackend.Member, len(others))
	var wg sync.WaitGroup
	for i, o := range others {
		res[i] = upgradebackend.Member{ID: o.ID, Name: o.ID}
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			var st internalapi.State
			if err := u.m.Client.Do(cctx, o.ID, http.MethodGet, "/state", nil, &st); err == nil {
				res[i].Version, res[i].Reachable = st.Version, true
			}
		}()
	}
	wg.Wait()
	return append(out, res...), nil
}

// Major is the major of the PostgreSQL of this server's instance (the cluster has one).
func (u upgradeMembers) Major(ctx context.Context) (int, error) {
	v, err := u.m.LocalVersions(ctx)
	if err != nil {
		return 0, err
	}
	n, _, _ := strings.Cut(v.PostgreSQL, ".")
	major, err := strconv.Atoi(n)
	if err != nil {
		return 0, fmt.Errorf("the PostgreSQL version %q has no major number", v.PostgreSQL)
	}
	return major, nil
}

func (u upgradeMembers) Leader(ctx context.Context) (string, error) { return u.leaders.Get(ctx) }

// ---- the observer: what this build reads of the cluster

// upgradeObserver reads what the existing code of kingresd gives without a new reading: the unfinished task kinds, the versions of the code. The rest of the preflight (the groups
// and their standbys, the failover and the leases, check_cluster(), the alerts, the extensions of each database, the atomic visibility modes, the service state of the other servers)
// is named in Unread, so that the start is refused with that list and never decided on a guess; the health of a server in the wait step is read the same way (Detail says what is
// not read). The parts that read them are the next increment.
type upgradeObserver struct {
	db      *lateDB
	svc     *cluster.Service
	self    string
	members upgradeMembers
}

var upgradeUnread = []string{"the groups, their standbys and the failover and lease state", "check_cluster() of the databases", "the critical alerts", "the extensions of each database",
	"the atomic visibility modes", "the service state of the other servers"}

func (o upgradeObserver) Cluster(ctx context.Context) (upgradebackend.ClusterFacts, error) {
	f := upgradebackend.ClusterFacts{InternalVersion: internalapi.Version, Servers: map[string]upgradebackend.ServerFlags{}, Unread: upgradeUnread}
	ms, err := sysdb.Embedded()
	if err != nil {
		return f, err
	}
	for _, m := range ms {
		if m.Version > f.SysdbReadableMax {
			f.SysdbReadableMax = m.Version
		}
	}
	rows, err := o.db.Query(ctx, `SELECT DISTINCT kind FROM kingres_cp.task WHERE state IN ('pending', 'running', 'paused')`)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return f, err
		}
		f.ActiveTaskKinds = append(f.ActiveTaskKinds, k)
	}
	if err := rows.Err(); err != nil {
		return f, err
	}
	// this server: its instances are running when the manager says so
	if m := o.svc.Manager(); m != nil {
		running, _ := m.Running(ctx, cluster.NodeID)
		f.Servers[o.self] = upgradebackend.ServerFlags{ServiceRunning: true, InstancesRunning: running}
	}
	return f, nil
}

func (o upgradeObserver) Health(ctx context.Context, server, target string) (clusterupgrade.Health, error) {
	servers, err := o.members.Servers(ctx)
	if err != nil {
		return clusterupgrade.Health{}, err
	}
	for _, s := range servers {
		if s.ID == server {
			return clusterupgrade.Health{Reachable: s.Reachable, VersionIsTarget: s.Version == target,
				Detail: "the instances, the standbys and the leases of the server are not read by this build"}, nil
		}
	}
	return clusterupgrade.Health{Detail: "the server is not a member"}, nil
}

func (o upgradeObserver) FinalCheck(context.Context, clusterupgrade.Input) error {
	return fmt.Errorf("%w: the final check (versions, check_cluster(), the extension packages, the instances and the standbys)", upgradebackend.ErrNotWired)
}

// ---- the operator: what this build can do

type upgradeOperator struct {
	o     *ops.Ops
	svc   *cluster.Service
	audit func(context.Context, audit.Event)
	mu    sync.Mutex
	did   map[int64]bool
}

func (u *upgradeOperator) RecordStart(ctx context.Context, id int64, in clusterupgrade.Input) error {
	u.mu.Lock()
	done := u.did[id]
	if u.did == nil {
		u.did = map[int64]bool{}
	}
	u.did[id] = true
	u.mu.Unlock()
	if done {
		return nil
	}
	var servers []string
	for _, s := range in.Servers {
		servers = append(servers, s.ID)
	}
	tid := id
	u.audit(ctx, audit.Event{Actor: "system", Source: "system", Action: "upgrade.start", ResourceType: "cluster", ResourceID: "upgrade", Outcome: audit.OutcomeSuccess, TaskID: &tid,
		Details: map[string]any{"version": in.Version, "servers": servers, "taskId": id}})
	return nil
}

func (u *upgradeOperator) RestorePoint(ctx context.Context) error {
	in, ok := clusterupgrade.InputFrom(ctx)
	if !ok {
		return errors.New("the call does not belong to a run of the upgrade")
	}
	name := "upgrade-" + strings.ReplaceAll(in.Version, ".", "_") + "-" + strconv.FormatInt(time.Now().Unix(), 10)
	_, err := u.o.UpgradeRestorePoint(ctx, name)
	return err
}

func (u *upgradeOperator) ReadSettings(context.Context, []string) (map[string]string, error) {
	return nil, fmt.Errorf("%w: reading the routing settings of the cluster", upgradebackend.ErrNotWired)
}
func (u *upgradeOperator) WriteSettings(context.Context, map[string]string) error {
	return fmt.Errorf("%w: the configuration push of the routing settings", upgradebackend.ErrNotWired)
}
func (u *upgradeOperator) SwitchVisibilityOff(context.Context) error {
	return fmt.Errorf("%w: the atomic visibility modes", upgradebackend.ErrNotWired)
}
func (u *upgradeOperator) RestoreVisibility(context.Context) ([]string, error) {
	return nil, fmt.Errorf("%w: the atomic visibility modes", upgradebackend.ErrNotWired)
}

// MigrateSystem migrates the system database of this server, which is the manager leader's (the run asks it of the leader), and returns the schema version it reads back.
func (u *upgradeOperator) MigrateSystem(ctx context.Context) (int, error) {
	if err := u.svc.MigrateSystem(ctx); err != nil {
		return 0, err
	}
	c, err := u.svc.SystemConn(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return sysdb.Migrate(ctx, c)
}

func (u *upgradeOperator) UpdateExtensions(ctx context.Context, _ clusterupgrade.Input) error {
	dbs, err := u.o.UpgradeDatabases(ctx)
	if err != nil {
		return err
	}
	return u.o.UpgradeExtensions(ctx, dbs, ops.UpgradeExtensionOrder)
}

func (u *upgradeOperator) PrimariesDisplaced(context.Context) (bool, error) {
	return false, fmt.Errorf("%w: the displaced primaries", upgradebackend.ErrNotWired)
}
func (u *upgradeOperator) RestorePrimaries(context.Context) error {
	return fmt.Errorf("%w: the restore of the preferred primaries", upgradebackend.ErrNotWired)
}

// ---- the parts

// upgradeSpace reads the free space of the three volumes that the preflight looks at: the store, the installation and the data of the instances. The size of the data is the
// used space of its volume (an upper bound of what a copy of it would need).
func upgradeSpace(storeDir, dataDir string) func() upgradepeer.Space {
	return func() upgradepeer.Space {
		res := serverinfo.Resources(map[string]string{"store": storeDir, "opt": "/opt", "data": filepath.Join(dataDir, "instances")}, nil)
		var sp upgradepeer.Space
		for _, d := range res.Disks {
			if d.TotalBytes == nil || d.UsedBytes == nil {
				continue
			}
			free := *d.TotalBytes - *d.UsedBytes
			switch d.Purpose {
			case "store":
				sp.FreeStore = free
			case "opt":
				sp.FreeOpt = free
			case "data":
				sp.FreeData, sp.DataBytes = free, *d.UsedBytes
			}
		}
		return sp
	}
}

func fromImage() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	_, err := os.Stat("/run/.containerenv")
	return err == nil
}

// newUpgradeParts builds the upgrade of this server. It returns nil where the feature has no backend: no internal API, or a platform without Unix sockets.
func newUpgradeParts(dataDir, serverHost, version string, log *slog.Logger, svc *cluster.Service, members *membership.Manager, leaders *leader.Resolver, o *ops.Ops, auditEvent func(context.Context, audit.Event), calls *callTable) *upgradeParts {
	if members == nil || o == nil || runtime.GOOS != "linux" {
		return nil
	}
	platform := ""
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		platform, _ = upgradepeer.PlatformFromOSRelease(string(b), runtime.GOARCH)
	}
	storeDir := filepath.Join(dataDir, upgradeDir)
	store := &upgradestore.Store{Root: filepath.Join(storeDir, "releases")}
	agent := &upgradepeer.Agent{Helper: &helperclient.Client{Server: serverHost}, Store: store, Platform: platform, FromImage: fromImage(), Space: upgradeSpace(storeDir, dataDir)}
	for _, key := range upgradepeer.Calls {
		calls.Register(key, func(ctx context.Context, _ string, body []byte) (any, error) { return agent.Handle(ctx, key, body) })
	}
	db := &lateDB{}
	repo := upgradesvc.PGRepo{DB: db}
	peers := upgradepeer.Router{Self: serverHost, Local: agent, Remote: upgradepeer.Client{Peer: members.Client}}
	mem := upgradeMembers{m: members, leaders: leaders, self: serverHost, version: version}
	obs := upgradeObserver{db: db, svc: svc, self: serverHost, members: mem}
	trusted := func(ctx context.Context) ([]upgradestore.Key, error) {
		recs, err := repo.Keys(ctx)
		if err != nil {
			return nil, err
		}
		var out []upgradestore.Key
		for _, k := range recs {
			if k.State != "trusted" {
				continue
			}
			if pk, err := upgradestore.ParseKeyString(k.KeyString); err == nil {
				out = append(out, pk)
			}
		}
		return out, nil
	}
	gh := githubrel.New()
	planner := &upgradebackend.Planner{Repo: repo, Store: store, Members: mem, Obs: obs, Peers: peers, Keys: trusted}
	p := &upgradeParts{agent: agent, db: db, self: serverHost, leaders: leaders, log: log.With("component", "upgrade")}
	p.fetch = &upgradebackend.Fetcher{Repo: repo, Store: store, GitHub: gh, Keys: trusted, Peers: peers}
	p.cluster = &upgradebackend.Cluster{Repo: repo, Store: store, Members: mem, Obs: obs, Peers: peers, Plan: planner, Keys: trusted,
		Op: &upgradeOperator{o: o, svc: svc, audit: auditEvent}}
	p.svc = &upgradesvc.Service{Repo: repo, Topo: upgradebackend.Topology{Members: mem, Peers: peers, Repo: repo}, Tasks: upgradeTasks{o: o, db: db}, Source: gh,
		Keys: upgradebackend.Keys{Members: mem, Peers: peers}, Planner: planner, Uploads: &upgradesvc.Uploads{Root: filepath.Join(storeDir, "uploads")}, Store: store}
	p.svc.WireUploads()
	return p
}

// receive is the answer of POST /upgrade/receive on this server.
func (p *upgradeParts) receive(ctx context.Context, _ string, f internalapi.UpgradeFrame, body io.Reader) (any, error) {
	return p.agent.Receive(ctx, f, body)
}

// run is the job of the manager leader: the scheduled check, the fetch of what it found and the janitor, once a minute while this server leads.
func (p *upgradeParts) run(ctx context.Context) {
	t := time.NewTicker(upgradeTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		lctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		id, err := p.leaders.Get(lctx)
		cancel()
		if err != nil || id != p.self {
			continue
		}
		tctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		did, err := p.svc.Tick(tctx)
		cancel()
		switch {
		case err != nil && ctx.Err() == nil:
			p.log.Warn("the upgrade job failed", "error", err)
		case len(did) > 0:
			p.log.Info("the upgrade job ran", "did", strings.Join(did, "; "))
		}
	}
}

// upgradeReceiveOf is the receive call of the internal API for this server: nil (the call answers "not available") without the upgrade.
func upgradeReceiveOf(p *upgradeParts) func(context.Context, string, internalapi.UpgradeFrame, io.Reader) (any, error) {
	if p == nil {
		return nil
	}
	return p.receive
}
