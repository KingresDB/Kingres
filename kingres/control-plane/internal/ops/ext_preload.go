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

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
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
	for _, s := range g.reachable() {
		ps := api.PreloadServerState{ServerID: s.Server, Running: nzs(s.Preload), Configured: nzs(s.PreloadConfigured), PendingRestart: s.PreloadPending}
		ps.Differs = len(s.PreloadConfigured) > 0 && !equalLists(s.PreloadConfigured, eff)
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
	// MaxWorkers is max_worker_processes of the live instance, for the scratch instance (0: the default).
	MaxWorkers int `json:"maxWorkers,omitempty"`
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
	ScratchStart(ctx context.Context, libs []string, maxWorkers int) (instance.ScratchResult, error)
	SetExtraPreload(libs []string) error
	RestoreExtraPreload() error
	// Refresh brings the managed file of every instance of the server up to date with the list.
	Refresh(ctx context.Context) error
	// Restart restarts one instance, bracketed as the other restarts are.
	Restart(ctx context.Context, id int) error
}

type managerBackend struct {
	o *Ops
	m *instance.Manager
}

func (b managerBackend) Library(ctx context.Context, n string) (instance.LibraryFile, error) {
	return b.m.Library(ctx, n)
}
func (b managerBackend) ScratchStart(ctx context.Context, l []string, w int) (instance.ScratchResult, error) {
	return b.m.ScratchStart(ctx, l, w)
}
func (b managerBackend) SetExtraPreload(l []string) error { return b.m.SetExtraPreload(l) }
func (b managerBackend) RestoreExtraPreload() error       { return b.m.RestoreExtraPreload() }
func (b managerBackend) Refresh(ctx context.Context) error {
	for _, id := range b.m.IDs() {
		if _, err := b.m.EnsureConfig(id); err != nil {
			return fmt.Errorf("instance %d: %w", id, err)
		}
	}
	return nil
}
func (b managerBackend) Restart(ctx context.Context, id int) (err error) {
	if extra, _ := b.m.ExtraPreload(); len(extra) > 0 && b.o.Fault.PreloadRestartKilled(id) {
		// Tests only (fault-dir): the instance goes down in the middle of a restart that has the new list and does not come back.
		_ = b.m.Stop(ctx, id)
		return errors.New("the instance was stopped in the middle of its restart (fault injection)")
	}
	end, err := b.o.BeginConfigRestart(ctx, id)
	if err != nil {
		return err
	}
	defer func() { end(context.WithoutCancel(ctx), err) }()
	return b.m.Restart(ctx, id)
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
	}
	res, err := b.ScratchStart(ctx, p.Effective, p.MaxWorkers)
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
		err = o.preloadRollbackLocal(ctx)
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
		return extErr(problem.ServerRequirementMissing, "instance %d on server %s did not come back: %s (SQLSTATE KE004)", node, o.ServerHost, clipText(err.Error()))
	}
	return nil
}

func (o *Ops) preloadWriteLocal(ctx context.Context, extra []string) error {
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

func (o *Ops) preloadRollbackLocal(ctx context.Context) error {
	b, err := o.preloadLocal()
	if err != nil {
		return err
	}
	if err := b.RestoreExtraPreload(); err != nil {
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
	Order      []preloadStep `json:"order"`
	MaxWorkers int           `json:"maxWorkers"`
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
			for _, s := range p.Servers {
				steps = append(steps, task.Step{Name: fmt.Sprintf(stepPreloadCheck, s), Interruptible: true, Run: func(ctx context.Context, env *task.Env) error {
					return o.stepPreloadCheck(ctx, env, s)
				}})
			}
			for _, s := range p.Servers {
				steps = append(steps, task.Step{Name: fmt.Sprintf(stepPreloadWrite, s), Interruptible: true, Run: func(ctx context.Context, env *task.Env) error {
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
	op := preloadOp{Effective: p.Effective, MaxWorkers: p.MaxWorkers}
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
	return o.onEveryServer(ctx, env, []string{server}, "write the preload list",
		func() error { return o.preloadWriteLocal(ctx, p.Extra) },
		func(s string) error { return o.Fanout.Apply(ctx, s, ApplyPreloadWrite, op) })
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
	restart := func(x preloadStep) error {
		op := preloadOp{Instance: x.Instance, Port: x.Port}
		return o.onEveryServer(ctx, env, []string{x.Server}, "restart an instance",
			func() error { return o.restartLocal(ctx, x.Instance, x.Port) },
			func(s string) error { return o.Fanout.Apply(ctx, s, ApplyPreloadRestart, op) })
	}
	err = restart(st)
	if err == nil {
		return nil
	}
	rctx := context.WithoutCancel(ctx)
	var rbErr []string
	for _, s := range p.Servers {
		e := o.onEveryServer(rctx, env, []string{s}, "put the previous preload list back",
			func() error { return o.preloadRollbackLocal(rctx) },
			func(s string) error { return o.Fanout.Apply(rctx, s, ApplyPreloadRollback, preloadOp{}) })
		if e != nil {
			rbErr = append(rbErr, fmt.Sprintf("%s: %v", s, e))
		}
	}
	if e := o.preloadStore().Set(rctx, p.Previous); e != nil {
		rbErr = append(rbErr, "record: "+e.Error())
	}
	// The instances that run the new list: the earlier steps and this one.
	opposite := extregistry.DirectionRemove
	if p.Direction == extregistry.DirectionRemove {
		opposite = extregistry.DirectionAdd
	}
	var set []extregistry.Instance
	for _, x := range append(append([]preloadStep(nil), p.Order[:idx]...), st) {
		set = append(set, extregistry.Instance{Server: x.Server, ID: x.Instance, Role: x.Role, Group: x.Group, Port: x.Port})
	}
	var notBack []string
	for _, in := range extregistry.RestartOrder(opposite, set) {
		if e := restart(preloadStep{Server: in.Server, Instance: in.ID, Role: in.Role, Group: in.Group, Port: in.Port}); e != nil {
			_ = e
			notBack = append(notBack, fmt.Sprintf("instance %d on server %s", in.ID, in.Server))
		}
	}
	msg := fmt.Sprintf("instance %d on server %s did not come back with the new preload list (%s); the previous list was written on every server and %d instances were restarted with it", st.Instance, st.Server, clipText(err.Error()), len(set))
	if len(notBack) > 0 {
		msg += ", but they did not all come back with it: " + strings.Join(notBack, ", ") + ": start them by hand"
	}
	if len(rbErr) > 0 {
		msg += "; the rollback itself failed on: " + strings.Join(rbErr, ", ")
	}
	return &extError{code: problem.PreloadRolledBack, msg: msg}
}

// stepPreloadRead reads every server back: the configured list is the effective one, and after the restarts the running one too.
func (o *Ops) stepPreloadRead(ctx context.Context, env *task.Env) error {
	p, err := inputOf[preloadParams](env.Task)
	if err != nil {
		return err
	}
	rd := o.extReaderOrDefault()
	var bad []string
	for _, s := range p.Servers {
		st, err := rd.ServerState(ctx, s, "postgres", nil)
		if err != nil {
			bad = append(bad, s+" cannot be read")
			continue
		}
		if len(st.PreloadConfigured) > 0 && !equalLists(st.PreloadConfigured, p.Effective) {
			bad = append(bad, fmt.Sprintf("%s has the list %s", s, strings.Join(st.PreloadConfigured, ",")))
		} else if p.Restart && !equalLists(st.Preload, p.Effective) {
			bad = append(bad, fmt.Sprintf("%s runs the list %s", s, strings.Join(st.Preload, ",")))
		}
	}
	if len(bad) > 0 {
		return extErr(problem.ServerRequirementMissing, "the servers do not have one preload list: %s", strings.Join(bad, "; "))
	}
	return nil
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
	dir, added, removed, err := extregistry.PreloadDirection(p.Previous, p.Extra)
	if err != nil {
		return nil, problem.Validation("The list of libraries is invalid.", field("/libraries", err.Error(), "conflict"))
	}
	_ = added
	if len(removed) > 0 {
		installed, ierr := o.installedAcrossDatabases(ctx)
		if ierr != nil {
			return nil, ierr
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
			p.Order = append(p.Order, preloadStep{Server: in.Server, Instance: in.ID, Role: in.Role, Group: in.Group, Port: in.Port})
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
	rd := o.extReaderOrDefault()
	for _, db := range dbs {
		st, err := rd.ServerState(ctx, o.ServerHost, db, nil)
		if err != nil {
			return nil, fmt.Errorf("reading the extensions of database %s: %w", db, err)
		}
		for n := range st.Installed {
			out[n] = append(out[n], db)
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
			return out, ierr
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
	if derr == nil && dir != extregistry.DirectionNone {
		out.RestartPlan = o.restartPlan(ctx, dir)
	}
	out.Allowed = len(out.Blockers) == 0
	return out, nil
}
