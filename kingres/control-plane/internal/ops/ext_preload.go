// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The cluster-wide preload allowlist (phase 15, increment 5; design "Preload allowlist"). One ordered list of extra libraries for the whole cluster, applied
// to every server in one task: a check on every server first (the file, and a scratch instance that starts with the new list), then the write on every
// server, then the record, then (when asked) the restarts in the safe order, then a read back. A server that does not come back gets the previous list.

// Task kinds.
const (
	KindPreloadUpdate = "preload.update"
	KindPreloadCheck  = "preload.check"
)

// Kinds of ApplyLocal of the preload list.
const (
	// ApplyPreloadCheck: the libraries of the list exist in this installation and a scratch instance starts with the list.
	ApplyPreloadCheck = "preload.check"
	// ApplyPreloadWrite: this server's list of extra libraries is replaced and the managed file of each instance is brought up to date (the previous list is kept).
	ApplyPreloadWrite = "preload.write"
	// ApplyPreloadRollback: this server's previous list is put back.
	ApplyPreloadRollback = "preload.rollback"
	// ApplyPreloadRestart: one instance of this server is restarted.
	ApplyPreloadRestart = "preload.restart"
)

const preloadSetting = "preload.extra"

// preloadStore keeps the cluster-wide list of extra libraries.
type preloadStore interface {
	Get(ctx context.Context) ([]string, error)
	Set(ctx context.Context, libs []string) error
	// Progress and SetProgress keep what the running preload.update has done, so that a step that runs again after a change of the leader does not do it twice.
	Progress(ctx context.Context) (preloadProgress, error)
	SetProgress(ctx context.Context, p preloadProgress) error
}

// preloadProgress is the record of the restarts and of the rollback of one task (the task id says which).
type preloadProgress struct {
	Task int64 `json:"task"`
	// Restarted are the instances (ids of the catalog) restarted with the new list.
	Restarted []int `json:"restarted"`
	// RollingBack is set when the rollback started; RolledBack are the instances restarted again with the old list.
	RollingBack bool  `json:"rollingBack"`
	RolledBack  []int `json:"rolledBack"`
	// ReadBack are the instances (server/port) that the read back of the task restarted: it restarts one only once.
	ReadBack []string `json:"readBack,omitempty"`
	// WaitSince is when the read back of the task began to wait for the copy of a standby (empty: it does not wait); the wait is bounded from this moment, not by a timer of a run.
	WaitSince string `json:"waitSince,omitempty"`
}

func (p preloadProgress) restarted(id int) bool  { return containsInt(p.Restarted, id) }
func (p preloadProgress) rolledBack(id int) bool { return containsInt(p.RolledBack, id) }

func containsInt(l []int, x int) bool {
	for _, y := range l {
		if y == x {
			return true
		}
	}
	return false
}

type sysPreloadStore struct{ o *Ops }

func (s sysPreloadStore) Get(ctx context.Context) ([]string, error) {
	var out []string
	err := s.o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, preloadSetting).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &out)
	})
	return out, wrap(err)
}

func (s sysPreloadStore) Set(ctx context.Context, libs []string) error {
	if libs == nil {
		libs = []string{}
	}
	raw, _ := json.Marshal(libs)
	return wrap(s.o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2::jsonb)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, preloadSetting, string(raw))
		return err
	}))
}

const preloadProgressKey = "preload.progress"

func (s sysPreloadStore) Progress(ctx context.Context) (preloadProgress, error) {
	var out preloadProgress
	err := s.o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, preloadProgressKey).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &out)
	})
	return out, wrap(err)
}

func (s sysPreloadStore) SetProgress(ctx context.Context, p preloadProgress) error {
	raw, _ := json.Marshal(p)
	return wrap(s.o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2::jsonb)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, preloadProgressKey, string(raw))
		return err
	}))
}

func (o *Ops) preloadStore() preloadStore {
	if o.preloadStoreOverride != nil {
		return o.preloadStoreOverride
	}
	return sysPreloadStore{o: o}
}

// preloadTopology lists the instances of the cluster in the form the restart order needs.
type preloadTopology interface {
	Instances(ctx context.Context) ([]extregistry.Instance, error)
}

type catalogTopology struct{ o *Ops }

func (t catalogTopology) Instances(ctx context.Context) ([]extregistry.Instance, error) {
	var out []extregistry.Instance
	err := t.o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		// The system database is read only when the sharding extension is there and its schema is the extension's alone (extguard).
		info, err := extPresent(ctx, tx, extguard.Shard)
		if err != nil || !info.Present {
			return err
		}
		var have bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('kingres.node') IS NOT NULL`).Scan(&have); err != nil || !have {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT node_id, group_id, host, port, role FROM kingres.node WHERE is_active ORDER BY group_id, node_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var in extregistry.Instance
			var role string
			if err := rows.Scan(&in.ID, &in.Group, &in.Server, &in.Port, &role); err != nil {
				return err
			}
			in.Role = "standby"
			if role == "primary" {
				in.Role = "primary"
			}
			out = append(out, in)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, wrap(err)
	}
	standbys := map[int]bool{}
	for _, in := range out {
		if in.Role == "standby" {
			standbys[in.Group] = true
		}
	}
	for i := range out {
		out[i].HasStandby = standbys[out[i].Group]
	}
	return out, nil
}

// preloadHazardKinds are the tasks that change which instance is a primary, or stop and start instances, while a restart of the preload list goes on: a failover
// or a restore of the preferred primaries (the catalog role of an instance changes late in them, so checkInstanceRole alone does not see them), and an
// operator's stop or restart of an instance (the instance record that the other restarts are checked against).
var preloadHazardKinds = []string{"server.failover", "replication.restorePreferredPrimaries", "instance.stop", "instance.restart", "wal.move"}

// unfinishedHazard reads the system database for an unfinished task of preloadHazardKinds and returns its kind, or "". An answer that cannot be read is an error:
// the caller treats it like a task that is there, because nothing proves that there is none.
func (o *Ops) unfinishedHazard(ctx context.Context) (string, error) {
	if o.preloadFailoverOverride != nil {
		return o.preloadFailoverOverride(ctx)
	}
	var kind string
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT kind FROM kingres_cp.task WHERE kind = ANY($1) AND state IN ('pending', 'running', 'paused') ORDER BY id LIMIT 1`, preloadHazardKinds)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&kind)
		}
		return rows.Err()
	})
	return kind, err
}

// pauseForHazard pauses the preload task while a failover (or an instance restart) is unfinished, and also when that cannot be read. The task goes on when it is
// resumed (the exclusion of the database refuses the resume while the failover is unfinished); the roles are read again then.
func (o *Ops) pauseForHazard(ctx context.Context) error {
	kind, err := o.unfinishedHazard(ctx)
	switch {
	case err != nil:
		return task.Pause("The tasks of the system database cannot be read (" + clipText(err.Error()) + "), so it is not known that no failover runs: the preload change waits. Resume it when the cluster is reachable.")
	case kind != "":
		return task.Pause("A task of kind " + kind + " is unfinished: no instance is restarted for the preload list while it runs. Resume the preload task when it has ended; the roles of the instances are read again then.")
	}
	return nil
}

func (o *Ops) topology() preloadTopology {
	if o.preloadTopologyOverride != nil {
		return o.preloadTopologyOverride
	}
	return catalogTopology{o: o}
}

// restartPlan is the restart plan for a direction of change, over the instances of the cluster.
func (o *Ops) restartPlan(ctx context.Context, direction string) *api.PreloadRestartPlan {
	plan := &api.PreloadRestartPlan{Direction: direction, Steps: []api.PreloadRestartStep{}}
	ins, err := o.topology().Instances(ctx)
	if err != nil {
		return plan
	}
	for _, in := range extregistry.RestartOrder(direction, ins) {
		plan.Steps = append(plan.Steps, api.PreloadRestartStep{ServerID: in.Server, InstanceID: int32(in.ID), Role: in.Role, ShardGroupID: int32(in.Group), Outage: in.Outage()})
	}
	return plan
}

// fixedPreload is the fixed head of the preload list: the libraries of KingresDB, and whatever the installed layout adds.
// PreloadRecord is the cluster's list of extra preload libraries (the record of the task preload.update), in the order of the registry.
func (o *Ops) PreloadRecord(ctx context.Context) ([]string, error) {
	l, err := o.preloadStore().Get(ctx)
	if err != nil {
		return nil, err
	}
	return o.registry().SortedExtra(l), nil
}

func (o *Ops) fixedPreload() []string {
	if o.Local != nil && o.Local.Manager() != nil {
		return o.Local.Manager().FixedPreload()
	}
	return strings.Split(instance.PreloadLibraries, ",")
}

// ---------------------------------------------------------------- reading

// GetPreloadLibraries is getPreloadLibraries.
func (o *Ops) GetPreloadLibraries(ctx context.Context) (api.PreloadLibraries, error) {
	out := api.PreloadLibraries{Fixed: o.fixedPreload(), Servers: []api.PreloadServerState{}}
	extra, err := o.preloadStore().Get(ctx)
	if err != nil {
		return out, err
	}
	out.Extra = nzs(extra)
	eff, err := o.registry().Effective(out.Fixed, extra)
	if err != nil {
		eff = append(append([]string{}, out.Fixed...), extra...)
	}
	out.Effective = eff
	g := o.gather(ctx, "postgres", nil)
	out.Partial, out.MissingServers = len(g.missing) > 0, g.missing
	var names []string
	states := map[string]extServerState{}
	for _, s := range g.reachable() {
		names = append(names, s.Server)
		states[s.Server] = s
	}
	view := o.preloadCluster(ctx, names, states)
	for _, s := range g.reachable() {
		ps := api.PreloadServerState{ServerID: s.Server, Running: nzs(s.Preload), Configured: nzs(s.PreloadConfigured), PendingRestart: s.PreloadPending}
		ps.Differs = len(s.PreloadConfigured) > 0 && !equalLists(s.PreloadConfigured, eff)
		var mine []preloadInst
		for _, in := range view.Instances {
			if in.Server != s.Server {
				continue
			}
			mine = append(mine, in)
			// The server differs when ANY of its instances has or runs another list: the page showed "no difference" while a standby ran the old list.
			if instanceDiffers(in, eff) {
				ps.Differs = true
			}
			if in.pending() {
				ps.PendingRestart = true
			}
		}
		ps.Instances = instanceStates(mine, eff)
		out.Servers = append(out.Servers, ps)
	}
	return out, nil
}

func equalLists(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- the local side (ApplyLocal)

// preloadOp is the parameter of the kinds of the preload list.
type preloadOp struct {
	// Effective is the complete list that a check starts a scratch instance with.
	Effective []string `json:"effective,omitempty"`
	// Extra is the list of extra libraries to write.
	Extra []string `json:"extra,omitempty"`
	// Instance is the instance to restart.
	Instance int `json:"instance,omitempty"`
	// Port is the port of the instance: the server finds the directory of the instance by it.
	Port int `json:"port,omitempty"`
	// AddsPrewarm is set by a check of a change that adds pg_prewarm: only then a lack of worker slots is a refusal (phase 20).
	AddsPrewarm bool `json:"addsPrewarm,omitempty"`
}

func (o *Ops) preloadManager() (*instance.Manager, error) {
	if o.Local == nil || o.Local.Manager() == nil {
		return nil, errors.New("this server has no managed instance")
	}
	return o.Local.Manager(), nil
}

// preloadBackend is what the local side needs of the instance manager; the production one is the manager, tests supply their own.
type preloadBackend interface {
	Library(ctx context.Context, name string) (instance.LibraryFile, error)
	// ExtraPreload reads the file of the extra libraries of this server (an error when it is not valid).
	ExtraPreload() ([]string, error)
	// ExtensionFile gives the SHA-256 of a file of the extensions directory of the installation ("" when it is not there).
	ExtensionFile(rel string) (string, error)
	ScratchStart(ctx context.Context, libs []string) (instance.ScratchResult, error)
	SetExtraPreload(libs []string) error
	// Refresh brings the managed file of every instance of the server up to date with the list.
	Refresh(ctx context.Context) error
	// Restart restarts one instance, bracketed as the other restarts are, and waits until it is ready: a standby streams again, a primary has its standbys back.
	Restart(ctx context.Context, id int) error
}

type managerBackend struct {
	o *Ops
	m *instance.Manager
}

func (b managerBackend) Library(ctx context.Context, n string) (instance.LibraryFile, error) {
	return b.m.Library(ctx, n)
}
func (b managerBackend) ScratchStart(ctx context.Context, l []string) (instance.ScratchResult, error) {
	return b.m.ScratchStart(ctx, l, 0)
}
func (b managerBackend) ExtensionFile(rel string) (string, error) {
	sha, _, err := b.m.ExtensionFile(rel)
	return sha, err
}
func (b managerBackend) SetExtraPreload(l []string) error { return b.m.SetExtraPreload(l) }
func (b managerBackend) ExtraPreload() ([]string, error)  { return b.m.ExtraPreload() }
func (b managerBackend) Refresh(ctx context.Context) error {
	return b.m.EnsureAllConfigs()
}
func (b managerBackend) Restart(ctx context.Context, id int) (err error) {
	if extra, _ := b.m.ExtraPreload(); len(extra) > 0 && b.o.Fault.PreloadRestartKilled(id) {
		// Tests only (fault-dir): the instance goes down in the middle of a restart that has the new list and does not come back.
		_ = b.m.Stop(ctx, id)
		return errors.New("the instance was stopped in the middle of its restart (fault injection)")
	}
	streams := b.standbysStreaming(ctx, id) // before the restart: what a primary must have again afterwards
	end, err := b.o.BeginConfigRestart(ctx, id)
	if err != nil {
		return err
	}
	defer func() { end(context.WithoutCancel(ctx), err) }()
	if d := b.o.Fault.PreloadRestartSlowStopFor(); d > 0 {
		// Tests only (fault-dir): the instance is down for d, as for a stop with a long shutdown checkpoint, before the restart goes on.
		_ = b.m.Stop(ctx, id)
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	}
	res, err := b.m.RestartAdoptStaged(ctx, id) // the restart of a preload change takes up a staged memory change too (phase 20)
	if err != nil {
		return err
	}
	if res.RolledBack && b.o.Log != nil {
		b.o.Log.Warn("preload restart: the staged memory change did not start and was rolled back; the new preload list runs", "instance", id)
	}
	return b.waitStreaming(ctx, id, streams)
}

// standbysStreaming is the number of standbys that stream from the instance when it is a primary (0 for a standby or when it cannot be asked).
func (b managerBackend) standbysStreaming(ctx context.Context, id int) int {
	if b.o.Local == nil {
		return 0
	}
	c, err := b.o.Local.InstanceConn(ctx, id, "postgres")
	if err != nil {
		return 0
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var n int
	if err := c.QueryRow(ctx, `SELECT CASE WHEN pg_is_in_recovery() THEN 0 ELSE (SELECT count(*) FROM pg_stat_replication WHERE state = 'streaming') END`).Scan(&n); err != nil {
		return 0
	}
	return n
}

// waitStreaming waits until a restarted standby receives WAL again, and until a restarted primary has as many streaming standbys as it had: the next restart
// must not take the only copy of a group down while the first one has not caught up. It gives up after two minutes with an error.
func (b managerBackend) waitStreaming(ctx context.Context, id, want int) error {
	if b.o.Local == nil {
		return nil
	}
	deadline := time.Now().Add(2 * time.Minute)
	var last error
	for {
		last = func() error {
			c, err := b.o.Local.InstanceConn(ctx, id, "postgres")
			if err != nil {
				return err
			}
			defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
			var recovery bool
			if err := c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&recovery); err != nil {
				return err
			}
			if recovery {
				var status string
				if err := c.QueryRow(ctx, `SELECT coalesce((SELECT status FROM pg_stat_wal_receiver LIMIT 1), 'none')`).Scan(&status); err != nil {
					return err
				}
				if status != "streaming" {
					return fmt.Errorf("the standby does not stream yet (%s)", status)
				}
				return nil
			}
			var n int
			if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_stat_replication WHERE state = 'streaming'`).Scan(&n); err != nil {
				return err
			}
			if n < want {
				return fmt.Errorf("%d of %d standbys stream again", n, want)
			}
			return nil
		}()
		if last == nil {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("the instance is not ready after its restart: %w", last)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (o *Ops) preloadLocal() (preloadBackend, error) {
	if o.preloadBackendOverride != nil {
		return o.preloadBackendOverride, nil
	}
	m, err := o.preloadManager()
	if err != nil {
		return nil, err
	}
	return managerBackend{o: o, m: m}, nil
}

// preloadCheckLocal is ApplyPreloadCheck on this server: every extra library has its file in the package library directory, and a scratch instance
// started with the whole list comes up. Both failures are KE004 (the server lacks a requirement) and name the server.
func (o *Ops) preloadCheckLocal(ctx context.Context, p preloadOp) error {
	b, err := o.preloadLocal()
	if err != nil {
		return err
	}
	fixed := map[string]bool{}
	for _, f := range o.fixedPreload() {
		fixed[f] = true
	}
	major := 0
	platform := extregistry.DefaultPlatform
	for _, l := range p.Effective {
		if !instance.ValidLibraryName(l) {
			return errors.New("the library name is not valid")
		}
		if fixed[l] {
			continue // the fixed head is checked by the scratch start
		}
		lf, err := b.Library(ctx, l)
		if err != nil {
			return err
		}
		if !lf.Exists {
			return extErr(problem.ServerRequirementMissing, "the library %s is not in the library directory of this server (SQLSTATE KE004, missing)", l)
		}
		// The digest of the registry: PostgreSQL loads the library from the package library directory, the registry lists the files of the extensions
		// directory: BOTH files must have the digest (the file that is loaded and the verified copy that it links to). A library that the registry lists with no digest is accepted by the scratch start alone.
		e, ok := o.registry().PreloadEntry(l)
		if !ok {
			continue
		}
		if major == 0 {
			if st, err := o.extReaderOrDefault().ServerState(ctx, o.ServerHost, "postgres", nil); err == nil {
				major, platform = st.Major, st.platform()
			}
		}
		if e.Bundled && !e.Contrib && len(e.FilesForPlatform(major, platform)) == 0 {
			// No digest of this platform: nothing can be compared, so the library is not accepted (an empty loop below would pass it).
			return extErr(problem.ServerRequirementMissing, "the registry has no digests of %s for the platform %s of server %s (SQLSTATE KE004)", e.Name, platform, o.ServerHost)
		}
		for _, fl := range e.FilesForPlatform(major, platform) {
			if !strings.HasSuffix(fl.Path, "/"+l+".so") {
				continue
			}
			extSHA, _ := b.ExtensionFile(strings.TrimPrefix(fl.Path, extregistry.ExtdirPrefix))
			if lf.SHA256 != fl.SHA256 || extSHA != fl.SHA256 {
				return extErr(problem.ExtensionVersionMismatch, "the library %s on server %s does not have the digest of the registry (SQLSTATE KE003)", l, o.ServerHost)
			}
		}
	}
	if err := o.preloadSlotRule(ctx, p); err != nil {
		return err
	}
	res, err := b.ScratchStart(ctx, p.Effective)
	if err != nil {
		return err
	}
	if !res.OK {
		return extErr(problem.ServerRequirementMissing, "a scratch instance does not start with the list %s: %s (SQLSTATE KE004)", strings.Join(p.Effective, ","), res.Log)
	}
	return nil
}

func (o *Ops) applyPreloadKind(ctx context.Context, kind string, raw []byte) (bool, error) {
	switch kind {
	case ApplyPreloadCheck, ApplyPreloadWrite, ApplyPreloadRollback, ApplyPreloadRestart:
	default:
		return false, nil
	}
	var p preloadOp
	if err := strictJSON(raw, &p); err != nil {
		return true, err
	}
	var err error
	switch kind {
	case ApplyPreloadCheck:
		err = o.preloadCheckLocal(ctx, p)
	case ApplyPreloadWrite:
		err = o.preloadWriteLocal(ctx, p.Extra)
	case ApplyPreloadRollback:
		err = o.preloadWriteLocal(ctx, p.Extra)
	default:
		err = o.restartLocal(ctx, p.Instance, p.Port)
	}
	var ee *extError
	if errors.As(err, &ee) {
		return true, ee.callError()
	}
	return true, err
}

// restartLocal restarts one instance of this server. A failure is a final answer (a coded 409), not one that the step tries again for minutes: an instance that
// did not come back with the list is what the rollback is for.
func (o *Ops) restartLocal(ctx context.Context, node, port int) error {
	id := node
	if o.Local != nil && port != 0 {
		var err error
		if id, err = instanceByPort(o.Local.LocalInstances(), port); err != nil {
			return extErr(problem.ServerRequirementMissing, "server %s: %v (SQLSTATE KE004)", o.ServerHost, err)
		}
	}
	b, err := o.preloadLocal()
	if err != nil {
		return err
	}
	if err := b.Restart(ctx, id); err != nil {
		if errors.Is(err, instance.ErrServiceStopping) {
			// A code of its own: the answer crosses the internal API as a code, not as text, and the step of the leader stands down instead of rolling back.
			return extErr(serviceStoppingCode, "server %s: the service is stopping, so instance %d was not started again; the next start of the service starts it", o.ServerHost, node)
		}
		return extErr(problem.ServerRequirementMissing, "instance %d on server %s did not come back: %s (SQLSTATE KE004)", node, o.ServerHost, clipText(err.Error()))
	}
	return nil
}

func (o *Ops) preloadWriteLocal(ctx context.Context, extra []string) error {
	if d := o.Fault.PreloadWriteDelay(); d > 0 {
		// Tests only (fault-dir): the write begins late, so that a standby can be copied meanwhile.
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	}
	b, err := o.preloadLocal()
	if err != nil {
		return err
	}
	for _, l := range extra {
		if !instance.ValidLibraryName(l) {
			return errors.New("the library name is not valid")
		}
	}
	if err := b.SetExtraPreload(extra); err != nil {
		return err
	}
	return b.Refresh(ctx)
}

// ---------------------------------------------------------------- the tasks

// preloadParams is the input of both tasks.
type preloadParams struct {
	Actor     string   `json:"actor"`
	Servers   []string `json:"servers"`
	Previous  []string `json:"previous"`
	Extra     []string `json:"extra"`
	Effective []string `json:"effective"`
	Direction string   `json:"direction"`
	Restart   bool     `json:"restart"`
	// Order is the restart order (empty without Restart).
	Order []preloadStep `json:"order"`
}

type preloadStep struct {
	Server   string `json:"server"`
	Instance int    `json:"instance"`
	Role     string `json:"role"`
	Group    int    `json:"group"`
	Port     int    `json:"port"`
}

func (s preloadStep) name() string {
	return fmt.Sprintf("Restart instance %d (%s) on server %s", s.Instance, s.Role, s.Server)
}

const (
	stepPreloadCheck  = "Check the libraries on server %s"
	stepPreloadWrite  = "Write the list on server %s"
	stepPreloadRecord = "Record the list"
	stepPreloadRead   = "Read back"
)

// preloadServers is this server first, then the others by id: the servers of the cluster.
func (o *Ops) preloadServers(ctx context.Context) []string {
	s := []string{o.ServerHost}
	var rest []string
	for _, x := range o.others(ctx) {
		rest = append(rest, x.ID)
	}
	sort.Strings(rest)
	return append(s, rest...)
}

func (o *Ops) preloadDefinitions() []task.Definition {
	return []task.Definition{
		{Kind: KindPreloadUpdate, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[preloadParams](in)
			if err != nil {
				return nil, err
			}
			var steps []task.Step
			for i, s := range p.Servers {
				first := i == 0
				steps = append(steps, task.Step{Name: fmt.Sprintf(stepPreloadCheck, s), Interruptible: true, Run: func(ctx context.Context, env *task.Env) error {
					if first {
						// before anything is written or restarted: a server of an earlier version cannot be read back (rolling upgrade)
						if err := o.refuseUnsupportedPeers(ctx, p.Servers); err != nil {
							return err
						}
					}
					return o.stepPreloadCheck(ctx, env, s)
				}})
			}
			for i, s := range p.Servers {
				first := i == 0
				steps = append(steps, task.Step{Name: fmt.Sprintf(stepPreloadWrite, s), Interruptible: true, Run: func(ctx context.Context, env *task.Env) error {
					if first {
						// asked again just before the first write: a server that was unreachable at the request and at the first step may be back, and old
						if err := o.refuseUnsupportedPeers(ctx, p.Servers); err != nil {
							return err
						}
					}
					return o.stepPreloadWrite(ctx, env, s)
				}})
			}
			steps = append(steps, task.Step{Name: stepPreloadRecord, Run: o.stepPreloadRecord})
			if p.Restart {
				for i, st := range p.Order {
					steps = append(steps, task.Step{Name: st.name(), Run: func(ctx context.Context, env *task.Env) error {
						return o.stepPreloadRestart(ctx, env, i, st)
					}})
				}
			}
			return append(steps, task.Step{Name: stepPreloadRead, Interruptible: true, Run: o.stepPreloadRead}), nil
		}},
		{Kind: KindPreloadCheck, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[preloadParams](in)
			if err != nil {
				return nil, err
			}
			res := &checkResults{}
			var steps []task.Step
			for i, s := range p.Servers {
				last := i == len(p.Servers)-1
				steps = append(steps, task.Step{Name: fmt.Sprintf(stepPreloadCheck, s), Interruptible: true, Run: func(ctx context.Context, env *task.Env) error {
					err := o.stepPreloadCheck(ctx, env, s)
					res.record(s, err)
					if err != nil {
						_ = env.SetDetail(ctx, err.Error())
					} else {
						_ = env.SetDetail(ctx, "ok")
					}
					if last {
						return res.err()
					}
					return nil
				}})
			}
			return steps, nil
		}},
	}
}

// checkResults collects the outcome of each server of a preload.check: the task goes on after a server failed and ends failed when any did.
type checkResults struct {
	failed []*extError
	other  error
}

func (c *checkResults) record(server string, err error) {
	if err == nil {
		return
	}
	if ee, ok := asExtError(server, err).(*extError); ok {
		c.failed = append(c.failed, ee)
		return
	}
	c.other = err
}

func (c *checkResults) err() error {
	if len(c.failed) == 0 {
		return c.other
	}
	msgs := make([]string, len(c.failed))
	for i, e := range c.failed {
		msgs[i] = e.msg
	}
	return &extError{code: c.failed[0].code, msg: strings.Join(msgs, "; ")}
}

func (o *Ops) stepPreloadCheck(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[preloadParams](env.Task)
	if err != nil {
		return err
	}
	op := preloadOp{Effective: p.Effective, AddsPrewarm: addsPrewarm(p.Previous, p.Extra)}
	return o.onEveryServer(ctx, env, []string{server}, "check the preload list",
		func() error { return o.preloadCheckLocal(ctx, op) },
		func(s string) error { return o.Fanout.Apply(ctx, s, ApplyPreloadCheck, op) })
}

func (o *Ops) stepPreloadWrite(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[preloadParams](env.Task)
	if err != nil {
		return err
	}
	op := preloadOp{Extra: p.Extra}
	err = o.onEveryServer(ctx, env, []string{server}, "write the preload list",
		func() error { return o.preloadWriteLocal(ctx, p.Extra) },
		func(s string) error { return o.Fanout.Apply(ctx, s, ApplyPreloadWrite, op) })
	if err == nil {
		return nil
	}
	// The servers written before this one (and this one, perhaps half) go back to the list they had; the record was not changed yet.
	rctx := context.WithoutCancel(ctx)
	rbErr := o.rollbackLists(rctx, env, p)
	msg := fmt.Sprintf("the new preload list could not be written on server %s (%s); the previous list was written back on every server", server, clipText(err.Error()))
	if len(rbErr) > 0 {
		msg += "; the rollback itself failed on: " + strings.Join(rbErr, ", ")
	}
	return &extError{code: problem.PreloadRolledBack, msg: msg}
}

// rollbackLists writes the previous list, which the task recorded, on every server and into the record, with the same code for a failed write and for a
// failed restart. It returns the servers where that failed.
func (o *Ops) rollbackLists(ctx context.Context, env *task.Env, p preloadParams) []string {
	var failed []string
	op := preloadOp{Extra: p.Previous}
	for _, s := range p.Servers {
		e := o.onEveryServer(ctx, env, []string{s}, "put the previous preload list back",
			func() error { return o.preloadWriteLocal(ctx, p.Previous) },
			func(s string) error { return o.Fanout.Apply(ctx, s, ApplyPreloadRollback, op) })
		if e != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", s, e))
		}
	}
	if e := o.preloadStore().Set(ctx, p.Previous); e != nil {
		failed = append(failed, "record: "+e.Error())
	}
	return failed
}

func (o *Ops) stepPreloadRecord(ctx context.Context, env *task.Env) error {
	p, err := inputOf[preloadParams](env.Task)
	if err != nil {
		return err
	}
	return o.preloadStore().Set(ctx, p.Extra)
}

// stepPreloadRestart restarts one instance. When it does not come back the previous list is written on every server and put back into the record, and
// every instance that has been restarted with the new list (the earlier steps and this one) is restarted again with the old one, in the order of the opposite
// direction (adding is undone like a removal); the task then ends with preload_rolled_back naming the instance.
func (o *Ops) stepPreloadRestart(ctx context.Context, env *task.Env, idx int, st preloadStep) error {
	p, err := inputOf[preloadParams](env.Task)
	if err != nil {
		return err
	}
	store := o.preloadStore()
	prog, err := store.Progress(ctx)
	if err != nil {
		return err
	}
	if prog.Task != env.Task.ID {
		prog = preloadProgress{Task: env.Task.ID}
	}
	if prog.RollingBack {
		// An earlier run of this step began the rollback and was interrupted: go on with it.
		return o.rollbackRestart(ctx, env, p, idx, st, prog, errors.New("the rollback was interrupted and is continued"))
	}
	if prog.restarted(st.Instance) {
		return nil // an earlier run of this step restarted it already
	}
	// A failover that started after the order of the task was made changes the roles late (the catalog says so when it is over), so the roles alone do not
	// stop it: look for the task itself, before every restart.
	if err := o.pauseForHazard(ctx); err != nil {
		return err
	}
	// An instance that an operator stopped on purpose, or whose server's service is being stopped, is not started by the task: it pauses and names it.
	if in, held := o.heldStep(ctx, st); held {
		return task.Pause(heldText(in) + ". The list is written and recorded everywhere. Start the instance (or let the service start) and resume the task, or leave it stopped and cancel the task.")
	}
	if err := o.checkInstanceRole(ctx, st); err != nil {
		return o.rollbackRestart(ctx, env, p, idx, st, prog, err)
	}
	if err := o.restartStep(ctx, env, st); err != nil {
		if ctx.Err() != nil {
			// The lease was not confirmed in time (or the server is shutting down): this run no longer acts for the task, so it writes nothing (a deposed run
			// must not roll back). The manager has started the instance again; the next holder of the task runs this step again.
			return err
		}
		if isServiceStopping(err) {
			// The service of the server that holds the instance was told to stop (systemctl stop, a restart of the service): the instance was not started, and the
			// change is not undone for it (a rollback would restart instances, and start this one behind the stop). The step stands down as for a lost lease; the next
			// run of it finds the server again when its service has started.
			return fmt.Errorf("%w: %s", task.ErrLeaseLost, err.Error())
		}
		return o.rollbackRestart(ctx, env, p, idx, st, prog, err)
	}
	prog.Restarted = append(prog.Restarted, st.Instance)
	return store.SetProgress(ctx, prog)
}

// preloadRestartCover is how long the lease of the task is lengthened for the restart of the instance that holds the system database (the primary of the
// map group): the task lease is a row of that very database, so no renewal can reach it from the stop until the start has finished. It is the longest that
// a stop (pg_ctl -t 60 by default) and a start (90 s by default) may take, with room. A restart that takes longer loses the lease anyway and is then handled
// as a lost lease: the manager starts the instance again, the step ends without a rollback and the next holder of the task runs it again.
const preloadRestartCover = 5 * time.Minute

// serviceStoppingCode is the code of the answer that the service of a server is being stopped (internal to the control plane: it crosses the internal API and ends in
// the log, never in a response of the REST API).
const serviceStoppingCode problem.Code = "service_stopping"

// isServiceStopping says that err is the answer of a server whose service is being stopped, from this server (the sentinel of the manager) or from another one (the code).
func isServiceStopping(err error) bool {
	if errors.Is(err, instance.ErrServiceStopping) {
		return true
	}
	var ee *extError
	return errors.As(err, &ee) && ee.code == serviceStoppingCode
}

func (o *Ops) restartStep(ctx context.Context, env *task.Env, x preloadStep) error {
	return o.restartStepCovered(ctx, env, x, true)
}

// restartStepCovered restarts an instance of the order. strict says that a lease that cannot be lengthened stops the restart before anything is stopped (the
// rollback is not strict: it must try to bring the instances back whatever the store says).
func (o *Ops) restartStepCovered(ctx context.Context, env *task.Env, x preloadStep, strict bool) error {
	if x.Group == 0 && x.Role == "primary" {
		cover := o.Fault.PreloadRestartCover()
		if cover == 0 {
			cover = preloadRestartCover
		}
		restore, err := env.ExtendLease(ctx, cover)
		if err != nil {
			if strict || errors.Is(err, task.ErrLeaseLost) {
				return err
			}
		} else {
			defer restore()
		}
	}
	op := preloadOp{Instance: x.Instance, Port: x.Port}
	return o.onEveryServer(ctx, env, []string{x.Server}, "restart an instance",
		func() error { return o.restartLocal(ctx, x.Instance, x.Port) },
		func(s string) error { return o.Fanout.Apply(ctx, s, ApplyPreloadRestart, op) })
}

// checkInstanceRole reads the topology again: the order of the task was made earlier, and an instance that is not what it was (a standby that was promoted, an
// instance that left the catalog) must not be restarted as if it were. The exclusion of the tasks keeps a failover out while the task runs; this is the check
// for a change that the control plane did not make.
func (o *Ops) checkInstanceRole(ctx context.Context, st preloadStep) error {
	ins, err := o.topology().Instances(ctx)
	if err != nil {
		return extErr(problem.ServerRequirementMissing, "the instances of the cluster cannot be read: %s", clipText(err.Error()))
	}
	if len(ins) == 0 && st.Server == o.ServerHost {
		// The catalog has no node rows (a cluster made with sharding off): the instances of this server are the order, as when the order was made.
		ins = o.localInstancesAsOrder(ctx)
	}
	for _, in := range ins {
		if in.ID == st.Instance && in.Server == st.Server {
			if in.Role != st.Role {
				return extErr(problem.FailoverInProgress, "instance %d on server %s is a %s now, it was a %s when the task was made (a failover?)", st.Instance, st.Server, in.Role, st.Role)
			}
			return nil
		}
	}
	return extErr(problem.FailoverInProgress, "instance %d on server %s is not in the catalog any more", st.Instance, st.Server)
}

// rollbackRestart is the rollback of a failed restart: the previous list is written on every server and into the record, and every instance that has been
// restarted with the new list (the earlier steps and this one) is restarted again with the old one, in the order of the opposite direction (adding is undone
// like a removal). Each stage is recorded, so that a leader that takes over the task goes on where this one stopped. The task ends with preload_rolled_back.
func (o *Ops) rollbackRestart(ctx context.Context, env *task.Env, p preloadParams, idx int, st preloadStep, prog preloadProgress, cause error) error {
	rctx := context.WithoutCancel(ctx)
	store := o.preloadStore()
	prog.RollingBack = true
	rbErr := o.rollbackLists(rctx, env, p)
	if e := store.SetProgress(rctx, prog); e != nil {
		rbErr = append(rbErr, "progress: "+e.Error())
	}
	opposite := extregistry.DirectionRemove
	if p.Direction == extregistry.DirectionRemove {
		opposite = extregistry.DirectionAdd
	}
	// The roles are those of now: the ones that the task saved are stale after a promotion.
	current := map[string]string{}
	if ins, e := o.topology().Instances(rctx); e == nil {
		for _, in := range ins {
			current[fmt.Sprintf("%s/%d", in.Server, in.ID)] = in.Role
		}
	}
	var set []extregistry.Instance
	for _, x := range append(append([]preloadStep(nil), p.Order[:idx]...), st) {
		role := x.Role
		if r, ok := current[fmt.Sprintf("%s/%d", x.Server, x.Instance)]; ok {
			role = r
		}
		set = append(set, extregistry.Instance{Server: x.Server, ID: x.Instance, Role: role, Group: x.Group, Port: x.Port})
	}
	var notBack, notStarted []string
	for _, in := range extregistry.RestartOrder(opposite, set) {
		if prog.rolledBack(in.ID) {
			continue
		}
		// A failover that runs now must not meet the restarts of the rollback either: the rollback stops where it is (it is recorded) and goes on when the task
		// is resumed.
		if perr := o.pauseForHazard(rctx); perr != nil {
			if e := store.SetProgress(rctx, prog); e != nil {
				return e
			}
			return perr
		}
		x := preloadStep{Server: in.Server, Instance: in.ID, Role: in.Role, Group: in.Group, Port: in.Port}
		// An instance that an operator stopped on purpose, or on a server whose service is being stopped, is not started by the rollback either: the old list is
		// written for it as for the others (it starts with it when it is started), and the error names it.
		if h, held := o.heldStep(rctx, x); held {
			why := "stopped by the operator"
			if h.Held == "service" {
				why = "service stopping"
			}
			notStarted = append(notStarted, fmt.Sprintf("instance %d on server %s (not restarted: %s; it starts with the previous list when it is started)", in.ID, in.Server, why))
			prog.RolledBack = append(prog.RolledBack, in.ID)
			if e := store.SetProgress(rctx, prog); e != nil {
				rbErr = append(rbErr, "progress: "+e.Error())
			}
			continue
		}
		if e := o.restartStepCovered(rctx, env, x, false); e != nil {
			if isServiceStopping(e) {
				return fmt.Errorf("%w: %s", task.ErrLeaseLost, e.Error()) // nothing is started behind the stop of the service; the next run goes on
			}
			notBack = append(notBack, fmt.Sprintf("instance %d on server %s", in.ID, in.Server))
			continue
		}
		prog.RolledBack = append(prog.RolledBack, in.ID)
		if e := store.SetProgress(rctx, prog); e != nil {
			rbErr = append(rbErr, "progress: "+e.Error())
		}
	}
	msg := fmt.Sprintf("instance %d on server %s did not come back with the new preload list (%s); the previous list was written on every server and %d instances were restarted with it", st.Instance, st.Server, clipText(cause.Error()), len(set))
	if len(notBack) > 0 {
		msg += ", but they did not all come back with it: " + strings.Join(notBack, ", ") + ": start them by hand"
	}
	if len(notStarted) > 0 {
		msg += "; " + strings.Join(notStarted, ", ")
	}
	if len(rbErr) > 0 {
		msg += "; the rollback itself failed on: " + strings.Join(rbErr, ", ")
	}
	return &extError{code: problem.PreloadRolledBack, msg: msg}
}

// ---------------------------------------------------------------- the requests

func (o *Ops) preloadPrepare(ctx context.Context, actor string, libs []string) (preloadParams, error) {
	p := preloadParams{Actor: actor}
	fixed := o.fixedPreload()
	var errs []problem.FieldError
	for _, pr := range o.registry().ValidatePreload(fixed, libs) {
		errs = append(errs, field("/libraries", pr.Library+" "+pr.Message, "unknown_value"))
	}
	if len(errs) > 0 {
		return p, problem.Validation("The list of libraries is invalid.", errs...)
	}
	eff, err := o.registry().Effective(fixed, libs)
	if err != nil {
		return p, problem.Validation("The list of libraries is invalid.", field("/libraries", err.Error(), "unknown_value"))
	}
	prev, err := o.preloadStore().Get(ctx)
	if err != nil {
		return p, err
	}
	p.Extra, p.Previous, p.Effective, p.Servers = o.registry().SortedExtra(libs), prev, eff, o.preloadServers(ctx)
	return p, nil
}

// PreparePreloadCheck validates the list of checkPreloadLibraries and returns the task input.
func (o *Ops) PreparePreloadCheck(ctx context.Context, actor string, req api.PreloadCheckRequest) (any, error) {
	p, err := o.preloadPrepare(ctx, actor, req.Libraries)
	if err != nil {
		return nil, err
	}
	if eng := o.Engine(); eng != nil {
		for _, k := range []string{KindPreloadCheck, KindPreloadUpdate} {
			if yes, _ := eng.ActiveFor(ctx, k, "cluster", "preload"); yes {
				return nil, problem.New(problem.OperationInProgress, "A preload task is running; wait until it has finished.")
			}
		}
	}
	return p, nil
}

// PreparePreloadUpdate validates the request of setPreloadLibraries and returns the task input.
func (o *Ops) PreparePreloadUpdate(ctx context.Context, actor string, req api.PreloadUpdateRequest) (any, error) {
	if req.Restart && !req.AcknowledgeDowntime {
		return nil, problem.Validation("The downtime must be acknowledged.", field("/acknowledgeDowntime", "must be true with restart: restarting a primary is downtime for its shard group", "required"))
	}
	p, err := o.preloadPrepare(ctx, actor, req.Libraries)
	if err != nil {
		return nil, err
	}
	// A standby that is being copied meets the list half way: the change waits until it streams (the read back of the task is for a copy that begins later).
	if err := o.refuseWhileCopying(ctx); err != nil {
		return nil, err
	}
	// A server of an earlier version cannot be read back (rolling upgrade): refused before anything is written or restarted, and asked again at the first step.
	if err := o.refuseUnsupportedPeers(ctx, o.preloadServers(ctx)); err != nil {
		return nil, asProblem(err)
	}
	dir, added, removed, err := extregistry.PreloadDirection(p.Previous, p.Extra)
	if err != nil {
		return nil, problem.Validation("The list of libraries is invalid.", field("/libraries", err.Error(), "conflict"))
	}
	_ = added
	var differing map[string]bool // set when the direction comes from what the servers run: only these servers are restarted
	if dir == extregistry.DirectionNone && req.Restart {
		// The record already holds this list (an earlier task wrote it and did not finish the restarts): what has to change is what the servers run. A
		// repeated request, or the undo of it, then restarts what runs another list, instead of finding nothing to do and failing at the read back for ever.
		d, rem, diff, derr := o.directionFromServers(ctx, p)
		if derr != nil {
			return nil, problem.Validation("The list of libraries is invalid.", field("/libraries", derr.Error(), "conflict"))
		}
		dir, removed, differing = d, rem, diff
	}
	if len(removed) > 0 {
		installed, ierr := o.installedAcrossDatabases(ctx)
		if ierr != nil {
			return nil, asProblem(ierr)
		}
		if gerr := o.guardRemovedLibrarySettings(ctx, removed); gerr != nil {
			return nil, gerr
		}
		blocked := o.registry().RemovalBlockers(removed, installed)
		if len(blocked) > 0 {
			var reasons []api.SwitchBlocker
			libs := make([]string, 0, len(blocked))
			for l := range blocked {
				libs = append(libs, l)
			}
			sort.Strings(libs)
			for _, l := range libs {
				reasons = append(reasons, mkBlocker(blkDependents, "The library "+l+" is needed by an installed extension.", "Remove the extension first.", ke008, "catalogues", blocked[l]...))
			}
			pr := problem.New(problem.ExtensionHasDependents, "A library cannot be removed while an extension that needs it is installed (SQLSTATE KE008).")
			pr.Reasons = reasonsOf("preload", reasons)
			return nil, pr
		}
	}
	p.Direction, p.Restart = dir, req.Restart
	if req.Restart {
		ins, err := o.topology().Instances(ctx)
		if err != nil {
			return nil, err
		}
		if len(ins) == 0 {
			ins = o.localInstancesAsOrder(ctx)
		}
		for _, in := range extregistry.RestartOrder(dir, ins) {
			if differing != nil && !differing[in.Server] {
				continue
			}
			p.Order = append(p.Order, preloadStep{Server: in.Server, Instance: in.ID, Role: in.Role, Group: in.Group, Port: in.Port})
		}
		if o.Fanout == nil {
			for _, st := range p.Order {
				if st.Server != o.ServerHost {
					return nil, problem.New(problem.ServerRequirementMissing, "The cluster has other servers (for example "+st.Server+"), but this server runs without the internal API, so the restarts cannot be made: set internal-listen on every server of the cluster and restart them, then change the list again. Nothing was changed.")
				}
			}
		}
	}
	if eng := o.Engine(); eng != nil {
		for _, k := range []string{KindPreloadCheck, KindPreloadUpdate, "config.apply", "config.restart"} {
			if yes, _ := eng.ActiveFor(ctx, k, subjectTypeFor(k), subjectIDFor(k)); yes {
				return nil, problem.New(problem.OperationInProgress, "A configuration or preload task is running; wait until it has finished.")
			}
		}
	}
	return p, nil
}

func subjectTypeFor(kind string) string {
	if strings.HasPrefix(kind, "config.") {
		return "config"
	}
	return "cluster"
}

func subjectIDFor(kind string) string {
	switch kind {
	case "config.apply":
		return "cluster"
	case "config.restart":
		return "restart"
	}
	return "preload"
}

// localInstancesAsOrder is the instance list of a cluster whose catalog has no node rows yet (a single server): this server's own instances.
func (o *Ops) localInstancesAsOrder(ctx context.Context) []extregistry.Instance {
	var out []extregistry.Instance
	if o.Local == nil {
		return out
	}
	for _, li := range o.Local.LocalInstances() {
		role := "primary"
		if li.Role.Role == instance.RoleStandby {
			role = "standby"
		}
		out = append(out, extregistry.Instance{Server: o.ServerHost, ID: li.ID, Role: role, Group: int(li.Role.Group)})
	}
	return out
}

// installedAcrossDatabases maps each extension to the databases it is installed in (on this server: the catalog of extensions is the same on every one).
func (o *Ops) installedAcrossDatabases(ctx context.Context) (map[string][]string, error) {
	dbs, err := o.databaseNames(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, db := range dbs {
		g := o.gather(ctx, db, nil)
		if len(g.missing) > 0 {
			ids := make([]string, 0, len(g.missing))
			for _, m := range g.missing {
				ids = append(ids, m.ServerID)
			}
			// Fail closed: an extension installed on the server that cannot be read would need the library.
			return nil, extErr(problem.ServerRequirementMissing, "the extensions of database %s cannot be read on server %s: no library is removed while a server is unknown (SQLSTATE KE004)", db, strings.Join(ids, ", "))
		}
		seen := map[string]bool{}
		for _, st := range g.reachable() {
			for n := range st.Installed {
				if !seen[n] {
					seen[n] = true
					out[n] = append(out[n], db)
				}
			}
		}
	}
	return out, nil
}

func (o *Ops) databaseNames(ctx context.Context) ([]string, error) {
	if o.databaseNamesOverride != nil {
		return o.databaseNamesOverride(ctx)
	}
	var out []string
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT datname FROM pg_catalog.pg_database WHERE NOT datistemplate AND datallowconn ORDER BY datname`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			out = append(out, n)
		}
		return rows.Err()
	})
	return out, wrap(err)
}

func clipText(s string) string {
	if len(s) > 160 {
		return s[:160] + "..."
	}
	return s
}

// instanceByPort finds the directory id of the local instance that listens on the port of the catalog.
func instanceByPort(list []cluster.LocalInstance, port int) (int, error) {
	for _, li := range list {
		if li.Port == port {
			return li.ID, nil
		}
	}
	return 0, fmt.Errorf("no instance of this server listens on port %d", port)
}

// PlanPreload is planPreloadLibraries: what setPreloadLibraries would do with the list, without a database and without a server being touched. An invalid list
// (a fixed library, a duplicate, a name that is not a library of the registry) is a validation error, as for the change itself; a change that adds and removes at
// once and the removal of a library that an installed extension needs are blockers.
func (o *Ops) PlanPreload(ctx context.Context, req api.PreloadCheckRequest) (api.PreloadPlan, error) {
	out := api.PreloadPlan{Direction: extregistry.DirectionNone, Added: []string{}, Removed: []string{}, Blockers: []api.SwitchBlocker{}}
	p, err := o.preloadPrepare(ctx, "", req.Libraries)
	if err != nil {
		return out, err
	}
	out.Effective = p.Effective
	dir, added, removed, derr := extregistry.PreloadDirection(p.Previous, p.Extra)
	out.Added, out.Removed = nzs(added), nzs(removed)
	if derr != nil {
		out.Blockers = append(out.Blockers, mkBlocker("mixedDirection", derr.Error(), "Make two changes: add first, then remove.", "", "registry"))
	} else {
		out.Direction = dir
	}
	if len(removed) > 0 {
		installed, ierr := o.installedAcrossDatabases(ctx)
		if ierr != nil {
			return out, asProblem(ierr)
		}
		blocked := o.registry().RemovalBlockers(removed, installed)
		libs := make([]string, 0, len(blocked))
		for l := range blocked {
			libs = append(libs, l)
		}
		sort.Strings(libs)
		for _, l := range libs {
			out.Blockers = append(out.Blockers, mkBlocker(blkDependents, "The library "+l+" is needed by an installed extension.", "Remove the extension first.", ke008, "catalogues", blocked[l]...))
		}
	}
	out.Blockers = append(out.Blockers, o.workerSlotBlockers(ctx, p.Effective, addsPrewarm(p.Previous, p.Extra))...)
	if derr == nil && dir != extregistry.DirectionNone {
		out.RestartPlan = o.restartPlan(ctx, dir)
	}
	out.Allowed = len(out.Blockers) == 0
	return out, nil
}

// directionFromServers is the direction of a change whose record already holds the wanted list: it compares the extra libraries that each server runs with the
// wanted ones. It returns the direction, the libraries that run and are not wanted (what a removal must check for dependent extensions) and the servers that run
// another list (only their instances are restarted). A server that cannot be read, or that reports no list, is a refusal: nothing is known about what it runs,
// and a request that restarted the others and then failed at the read back would leave it as it was.
func (o *Ops) directionFromServers(ctx context.Context, p preloadParams) (string, []string, map[string]bool, error) {
	fixed := map[string]bool{}
	for _, l := range o.fixedPreload() {
		fixed[l] = true
	}
	dir := extregistry.DirectionNone
	differing := map[string]bool{}
	removedSet := map[string]bool{}
	for _, s := range p.Servers {
		st, err := o.extReaderOrDefault().ServerState(ctx, s, "postgres", nil)
		if err != nil || len(st.Preload) == 0 {
			return dir, nil, nil, fmt.Errorf("server %s cannot be read, so it is not known which list it runs; try again when it answers", s)
		}
		var running []string
		for _, l := range st.Preload {
			if !fixed[l] {
				running = append(running, l)
			}
		}
		d, _, rem, derr := extregistry.PreloadDirection(running, p.Extra)
		if derr != nil {
			return dir, nil, nil, derr
		}
		if d == extregistry.DirectionNone {
			continue
		}
		differing[s] = true
		for _, l := range rem {
			removedSet[l] = true
		}
		switch {
		case dir == extregistry.DirectionNone:
			dir = d
		case dir != d:
			return dir, nil, nil, errors.New("the servers run lists that differ in both directions from the wanted one; bring them to one list with a change that only adds or only removes")
		}
	}
	var removed []string
	for l := range removedSet {
		removed = append(removed, l)
	}
	sort.Strings(removed)
	return dir, removed, differing, nil
}
