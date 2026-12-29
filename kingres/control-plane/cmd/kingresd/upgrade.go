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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/leader"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconfig"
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

// upgradeReserve is the space that stays free on the volume of the store (which is the volume of the data of the instances) after a file of a release or an upload is written.
const upgradeReserve = 4 << 30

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
	// who and tick are the manager leader and the job of a turn (nil: the resolver and the tick of the service); the tests give their own.
	who  func(ctx context.Context) (string, error)
	tick func(ctx context.Context) ([]string, error)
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

// ---- the audit of the start

// upgradeStart writes the audit event of the start of a run once per run: the record that it was written is in the state of the upgrade (the system database), so a leader
// that restarts or changes in the middle of the run does not write it again.
type upgradeStart struct {
	audit func(context.Context, audit.Event)
	repo  interface {
		MarkStartAudited(ctx context.Context, taskID int64) (bool, error)
	}
}

func (u *upgradeStart) RecordStart(ctx context.Context, id int64, in clusterupgrade.Input) error {
	first, err := u.repo.MarkStartAudited(ctx, id)
	if err != nil {
		return err // the step is repeated: the event is written when the record can be
	}
	if !first {
		return nil
	}
	var servers []string
	for _, s := range in.Servers {
		servers = append(servers, s.ID)
	}
	tid := id
	u.audit(ctx, audit.Event{Actor: "system", Source: "system", Action: "upgrade.start", ResourceType: "cluster", ResourceID: "upgrade", Outcome: audit.OutcomeSuccess, TaskID: &tid,
		Details: upgradeStartDetails(in, servers, id)})
	return nil
}

// restorePoint writes the restore point of the run (a WAL marker, not a backup).
func restorePoint(o *ops.Ops) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		in, ok := clusterupgrade.InputFrom(ctx)
		if !ok {
			return errors.New("the call does not belong to a run of the upgrade")
		}
		_, err := o.UpgradeRestorePoint(ctx, "upgrade-"+strings.ReplaceAll(in.Version, ".", "_"))
		return err
	}
}

// migrateSystem migrates the system database of this server, which is the manager leader's (the run asks it of the leader), and returns the schema version it reads back.
func migrateSystem(svc *cluster.Service) func(ctx context.Context) (int, error) {
	return func(ctx context.Context) (int, error) {
		if err := svc.MigrateSystem(ctx); err != nil {
			return 0, err
		}
		c, err := svc.SystemConn(ctx)
		if err != nil {
			return 0, err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		return sysdb.Migrate(ctx, c)
	}
}

func updateExtensions(o *ops.Ops) func(ctx context.Context, in clusterupgrade.Input) error {
	return func(ctx context.Context, _ clusterupgrade.Input) error {
		dbs, err := o.UpgradeDatabases(ctx)
		if err != nil {
			return err
		}
		if err := o.UpgradeExtensions(ctx, dbs, ops.UpgradeExtensionOrder); err != nil {
			return err
		}
		// the system database of every primary is not among dbs; the run does not end before it is at the version too (the next switchover promotes by it)
		if _, err := o.UpdateSystemExtensions(ctx); err != nil {
			o.Log.Warn("updating the extensions of the system database failed", "error", err)
		}
		if behind, _, err := o.SystemExtensionsBehind(ctx); err != nil {
			return fmt.Errorf("the system database of a primary cannot be read: %w", err)
		} else if len(behind) > 0 {
			return fmt.Errorf("the extensions of the system database are not at the version of the package: %v", behind)
		}
		// every server is at kingres_shard 0.16: the bounds of the partitions in the catalog are written from the leaves. What is left is reported by check_cluster, and
		// until then a time partition policy does not retire such a partition, so a failure here does not end the run.
		o.RepairPartitionBounds(ctx, dbs)
		return o.UpgradeThirdParty(ctx, dbs)
	}
}

// ---- the parts

// upgradeSpace reads the free space of the three volumes that the preflight looks at: the store, the installation and the data of the instances. The size of the data is the
// used space of its volume (an upper bound of what a copy of it would need).
func upgradeSpace(storeDir, dataDir string, free func(string) (int64, bool)) func() upgradepeer.Space {
	return func() upgradepeer.Space {
		// a directory that does not exist yet (the store of a server that has received nothing) is measured by the nearest one that does: the same volume
		res := serverinfo.Resources(map[string]string{"store": nearestDir(storeDir), "opt": nearestDir("/opt"), "data": nearestDir(filepath.Join(dataDir, "instances"))}, nil)
		var sp upgradepeer.Space
		for _, d := range res.Disks {
			if d.TotalBytes == nil || d.UsedBytes == nil {
				continue
			}
			left := *d.TotalBytes - *d.UsedBytes
			switch d.Purpose {
			case "store":
				sp.FreeStore = left
			case "opt":
				sp.FreeOpt = left
			case "data":
				sp.FreeData, sp.DataBytes = left, *d.UsedBytes
			}
		}
		// the free-space source decides for the volume of the store and of the data (in the build of the cluster tests a test can make them look full)
		if free != nil {
			if v, ok := free(nearestDir(storeDir)); ok {
				sp.FreeStore = v
			}
			if v, ok := free(nearestDir(filepath.Join(dataDir, "instances"))); ok {
				sp.FreeData = v
			}
		}
		return sp
	}
}

// nearestDir is the path itself when it is a directory, else the nearest parent that is one (so that the free space of its volume can be read).
func nearestDir(p string) string {
	for {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return p
		}
		p = parent
	}
}

func fromImage(orchestrator string) bool {
	return fromImageOf(orchestrator, func(p string) bool { _, err := os.Stat(p); return err == nil })
}

// fromImageOf says that a server runs from a container image: the marker file of Docker or Podman exists, or the orchestrator is Kubernetes (a pod
// of containerd or CRI-O has neither file, and a server of this orchestrator is always an image; without this the operator's upgrade reported NotAllImage).
func fromImageOf(orchestrator string, exists func(string) bool) bool {
	return orchestrator == "kubernetes" || exists("/.dockerenv") || exists("/run/.containerenv")
}

// imageServer is this server as the Upgrade page shows it when it is a container deployment (the official image, or a pod of Kubernetes), else nil. It serves a
// server that has no upgrade service, so that the status still says what it runs and how it is upgraded.
func imageServer(serverHost, version, orchestrator string, official bool) *upgradesvc.ServerState {
	if !official && orchestrator != "kubernetes" {
		return nil
	}
	platform := ""
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		platform, _ = upgradepeer.PlatformFromOSRelease(string(b), runtime.GOARCH)
	}
	return &upgradesvc.ServerState{ServerID: serverHost, Name: serverHost, Version: version, Platform: platform, Packages: []string{}, FromImage: true, Orchestrator: orchestrator}
}

// newUpgradeParts builds the upgrade of this server. It returns nil where the feature has no backend: no internal API, or a platform without Unix sockets.
func newUpgradeParts(configFile, dataDir, serverHost, version, orchestrator string, log *slog.Logger, svc *cluster.Service, members *membership.Manager, leaders *leader.Resolver, o *ops.Ops, cfgLeader *pgconfig.Leader, fo *failover.Service, auditEvent func(context.Context, audit.Event), calls *callTable) *upgradeParts {
	if members == nil || o == nil || runtime.GOOS != "linux" {
		return nil
	}
	platform := ""
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		platform, _ = upgradepeer.PlatformFromOSRelease(string(b), runtime.GOARCH)
	}
	storeDir := filepath.Join(dataDir, upgradeDir)
	store := &upgradestore.Store{Root: filepath.Join(storeDir, "releases"), Reserve: upgradeReserve, Free: upgradeFreeSource(dataDir)}
	_ = os.MkdirAll(store.Root, 0o700) // the store exists from the start: the status of a server that has received nothing can say how much room it has
	installUpgradeStepHook(serverHost)
	agent := &upgradepeer.Agent{Helper: &helperclient.Client{Server: serverHost, Socket: upgradeHelperSocket(serverHost)}, Store: store, Platform: platform, FromImage: fromImage(orchestrator), Orchestrator: orchestrator, Space: upgradeSpace(storeDir, dataDir, upgradeFreeSource(dataDir)), ConfigKeys: configKeysOf(configFile), ShippedKeys: shippedKeysOf(serverHost, log)}
	for _, key := range upgradepeer.Calls {
		calls.Register(key, func(ctx context.Context, _ string, body []byte) (any, error) { return agent.Handle(ctx, key, body) })
	}
	db := &lateDB{}
	repo := upgradesvc.PGRepo{DB: db}
	peers := upgradepeer.Router{Self: serverHost, Local: agent, Remote: upgradepeer.Client{Peer: members.Client}}
	mem := upgradeMembers{m: members, leaders: leaders, self: serverHost, version: version}
	tasks := upgradeTasks{o: o, db: db}
	cat := upgradebackend.SysCatalog{DB: db}
	obs := upgradebackend.ClusterObserver{Catalog: cat, Databases: upgradeDatabases{svc: svc, o: o}, Visibility: noVisibility{}, Members: mem, InternalVersion: internalapi.Version,
		Servers: upgradeServers{svc: svc, members: members, self: serverHost, cat: cat}}
	if ms, err := sysdb.Embedded(); err == nil {
		for _, m := range ms {
			obs.SysdbReadableMax = max(obs.SysdbReadableMax, m.Version)
		}
	}
	var vis upgradebackend.VisibilityPort = noVisibility{}
	start := &upgradeStart{audit: auditEvent, repo: repo}
	op := upgradebackend.OperatorImpl{Visibility: vis, Start: start.RecordStart, Point: restorePoint(o), Migrate: migrateSystem(svc), Extensions: updateExtensions(o)}
	if cfgLeader != nil {
		op.Settings = upgradeSettings{l: cfgLeader, tasks: tasks}
	}
	if fo != nil {
		op.Primaries = upgradePrimaries{fo: fo, tasks: tasks}
	}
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
	obs.Release = func(ctx context.Context, v string) (upgradebackend.Release, error) {
		major, err := mem.Major(ctx)
		if err != nil {
			return upgradebackend.Release{}, err
		}
		keys, err := trusted(ctx)
		if err != nil {
			return upgradebackend.Release{}, err
		}
		return upgradebackend.LoadRelease(store, keys, v, major)
	}
	gh := upgradeGitHub()
	planner := &upgradebackend.Planner{Repo: repo, Store: store, Members: mem, Obs: obs, Peers: peers, Keys: trusted}
	p := &upgradeParts{agent: agent, db: db, self: serverHost, leaders: leaders, log: log.With("component", "upgrade")}
	p.fetch = &upgradebackend.Fetcher{Repo: repo, Store: store, GitHub: gh, Keys: trusted, Peers: peers}
	p.cluster = &upgradebackend.Cluster{Repo: repo, Store: store, Members: mem, Obs: obs, Peers: peers, Plan: planner, Keys: trusted,
		Op: op}
	p.svc = &upgradesvc.Service{Repo: repo, Topo: upgradebackend.Topology{Members: mem, Peers: peers, Repo: repo}, Tasks: tasks, Source: gh, Restore: restoreOf(fo),
		Keys: upgradebackend.Keys{Members: mem, Peers: peers}, Planner: planner, Uploads: &upgradesvc.Uploads{Root: filepath.Join(storeDir, "uploads"), Reserve: upgradeReserve, Free: upgradeFreeSource(dataDir)}, Store: store}
	p.svc.WireUploads()
	p.svc.FinalCheck = obs.Consistency
	p.svc.RestoreRouting = p.cluster.RestoreRouting
	p.svc.Clean = upgradebackend.Cleaner{Members: mem, Peers: peers, Repo: repo}.Clean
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
		p.pass(ctx)
	}
}

// pass is one turn of the job: nothing when this server is not the manager leader (or when that cannot be told), else the tick of the service. It reports what it did to the log.
func (p *upgradeParts) pass(ctx context.Context) bool {
	who, tick := p.who, p.tick
	if who == nil {
		who = p.leaders.Get
	}
	if tick == nil {
		tick = p.svc.Tick
	}
	lctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	id, err := who(lctx)
	cancel()
	if err != nil || id != p.self {
		return false
	}
	tctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	did, err := tick(tctx)
	cancel()
	switch {
	case err != nil && ctx.Err() == nil:
		p.log.Warn("the upgrade job failed", "error", err)
	case len(did) > 0:
		p.log.Info("the upgrade job ran", "did", strings.Join(did, "; "))
	}
	return true
}

// upgradeReceiveOf is the receive call of the internal API for this server: nil (the call answers "not available") without the upgrade.
func upgradeReceiveOf(p *upgradeParts) func(context.Context, string, internalapi.UpgradeFrame, io.Reader) (any, error) {
	if p == nil {
		return nil
	}
	return p.receive
}

// cfgLeaderOf is the configuration leader of the parts (nil without configuration parts).
func cfgLeaderOf(p *configParts) *pgconfig.Leader {
	if p == nil {
		return nil
	}
	return p.leader
}

// upgradeStartDetails are the details of the audit event of the start. An image run adds who started it, who approved it and the digest of the image that was approved.
func upgradeStartDetails(in clusterupgrade.Input, servers []string, id int64) map[string]any {
	d := map[string]any{"version": in.Version, "servers": servers, "taskId": id}
	if in.IsImage() {
		d["variant"] = clusterupgrade.VariantImage
		d["driver"], d["approvedBy"], d["imageDigest"] = in.Driver, in.ApprovedBy, in.ImageDigest
	}
	return d
}

// shippedKeysOf reads the release keys of the image (ADR 0080) for the status of a server that has no helper, and only on the official image: the build marker and no helper
// binary (upgradepeer.ImageBuild). A package server in a container has its helper, which is the authority for its set; here it gets no keys from the files and no warning.
// What the reader ignores is logged once for each different set of warnings, not at every status call.
func shippedKeysOf(server string, log *slog.Logger) func() []helperclient.KeyInfo {
	return shippedKeysWith(server, log, func() bool { return upgradepeer.ImageBuild(upgradepeer.ImageMarker, upgradepeer.HelperPath, nil) }, upgradepeer.ShippedKeys{})
}

func shippedKeysWith(server string, log *slog.Logger, image func() bool, reader upgradepeer.ShippedKeys) func() []helperclient.KeyInfo {
	var mu sync.Mutex
	last := ""
	return func() []helperclient.KeyInfo {
		if !image() {
			return nil
		}
		var warns []string
		reader.Warn = func(w string) { warns = append(warns, w) }
		keys := reader.Read()
		sort.Strings(warns)
		text := strings.Join(warns, "\n")
		mu.Lock()
		changed := text != last
		last = text
		mu.Unlock()
		if changed && log != nil {
			for _, w := range warns {
				log.Warn(w, "component", "upgrade", "server", server)
			}
		}
		return keys
	}
}

// printShippedKeys prints "image-build: yes|no" and, on the official image, a line "<fingerprint> trusted|retired" for each shipped key, then the warnings to errw. It is the
// internal check of the image test: the same gate and the same reader as the status of the server, run as the user of the container.
func printShippedKeys(w, errw io.Writer) {
	if !upgradepeer.ImageBuild(upgradepeer.ImageMarker, upgradepeer.HelperPath, nil) {
		fmt.Fprintln(w, "image-build: no")
		return
	}
	fmt.Fprintln(w, "image-build: yes")
	for _, k := range (upgradepeer.ShippedKeys{Warn: func(s string) { fmt.Fprintln(errw, "warning: "+s) }}).Read() {
		state := "trusted"
		if k.Retired {
			state = "retired"
		}
		fmt.Fprintf(w, "%s %s\n", k.Fingerprint, state)
	}
}
