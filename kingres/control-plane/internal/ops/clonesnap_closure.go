// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The closure engine (design sections 8 and 9): the phases A to D of the quiet state of a database on every group, the record that lets any path put the database back,
// the fingerprint of the topology and the watch of a failover. A task that closes a database (a clone, a snapshot, a going back) uses closureSteps; the steps that copy
// are the task's own and are passed in.

// closureGroup is the instance that is the primary of a group, and the server that runs it.
type closureGroup struct {
	Group    int32
	Server   string
	Instance int
}

// closureTopo is the topology as the leader reads it.
type closureTopo struct {
	FP clonesnap.Fingerprint
}

// groups are the primaries of the fingerprint.
func (t closureTopo) groups() []closureGroup { return groupsOf(t.FP) }

func groupsOf(fp clonesnap.Fingerprint) []closureGroup {
	var out []closureGroup
	for _, p := range fp.Normalize().Primaries {
		out = append(out, closureGroup{Group: p.Group, Server: p.Server, Instance: p.Instance})
	}
	return out
}

// closureNet is what the engine needs from the cluster: the topology and one step on one instance. The live implementation is liveClosureNet; the tests supply a
// cluster of private instances.
type closureNet interface {
	Topology(ctx context.Context) (closureTopo, error)
	Step(ctx context.Context, g closureGroup, req clonesnap.StepRequest) (clonesnap.StepResult, error)
}

// CloneStepper is the part of the fanout that makes the internal call POST /clone/step on another server (membership.Manager implements it).
type CloneStepper interface {
	CloneStep(ctx context.Context, server string, req clonesnap.StepRequest) (clonesnap.StepResult, error)
}

func (o *Ops) closureNet() closureNet {
	if o.closureNetOverride != nil {
		return o.closureNetOverride
	}
	return liveClosureNet{o}
}

// closureError is an error of the closure with the code and the retry hint the task is recorded with (task.Coded).
type closureError struct {
	code  problem.Code
	msg   string
	retry bool
}

func (e *closureError) Error() string       { return e.msg }
func (e *closureError) TaskCode() string    { return string(e.code) }
func (e *closureError) TaskRetryable() bool { return e.retry }

func closureErr(code problem.Code, retry bool, format string, a ...any) error {
	return &closureError{code: code, msg: fmt.Sprintf(format, a...), retry: retry}
}

// stepError turns what a step call returned into the error of the task: an instance that is not a primary any more is a change of the layout (8.3), a server that cannot be
// reached is server_unreachable (retryable), a server of an earlier version is servers_mixed_versions.
func stepError(g closureGroup, err error) error {
	if err == nil {
		return nil
	}
	var ae *peerclient.APIError
	switch {
	case errors.Is(err, ErrNotPrimary), errors.As(err, &ae) && ae.Code == "not_primary":
		return closureErr(problem.LayoutChanged, true, "server %s no longer runs instance %d as the primary of group %d; the topology changed, so the closure stops", g.Server, g.Instance, g.Group)
	case errors.As(err, &ae) && (ae.Status == 404 || ae.Code == "not_found"):
		return closureErr(problem.ServersMixedVersions, false, "server %s does not know the calls of clone and snapshot (it runs an earlier version of KingresDB)", g.Server)
	case errors.Is(err, peerclient.ErrUnreachable):
		return closureErr(problem.ServerUnreachable, true, "server %s could not be reached for group %d: %v", g.Server, g.Group, err)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	}
	var ce *closureError
	if errors.As(err, &ce) {
		return err
	}
	return fmt.Errorf("group %d on server %s: %w", g.Group, g.Server, err)
}

// ---------------------------------------------------------------- the live network

type liveClosureNet struct{ o *Ops }

// Step runs one kind on the instance of g: here when this server runs it, else by the internal call.
func (n liveClosureNet) Step(ctx context.Context, g closureGroup, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	req.Instance = g.Instance
	if g.Server == n.o.ServerHost {
		return n.o.CloneStepLocal(ctx, req)
	}
	s, ok := n.o.Fanout.(CloneStepper)
	if !ok || s == nil {
		return clonesnap.StepResult{}, errors.New("this server cannot ask another server")
	}
	return s.CloneStep(ctx, g.Server, req)
}

// Topology reads the fingerprint of 8.3: the nodes of the system catalog (the map group primary's copy), the catalog term, the map version, the active servers and, for
// each group, the instance that is its primary (found from the instances that each server reports).
func (n liveClosureNet) Topology(ctx context.Context) (closureTopo, error) {
	t, _, err := n.topology(ctx, false)
	return t, err
}

// SweepTopology is the topology for the sweep of the private clone databases: a server that cannot report its instances, and a group whose primary cannot be found, are
// skipped and their groups are named in the second result, so that the groups that can be read are still swept. The closure of a clone uses Topology, which refuses.
func (n liveClosureNet) SweepTopology(ctx context.Context) (closureTopo, []int32, error) {
	return n.topology(ctx, true)
}

func (n liveClosureNet) topology(ctx context.Context, lenient bool) (closureTopo, []int32, error) {
	o := n.o
	var fp clonesnap.Fingerprint
	servers := []string{o.ServerHost}
	if o.Fanout != nil {
		others, err := o.Fanout.Others(ctx)
		if err != nil {
			return closureTopo{}, nil, closureErr(problem.ServerUnreachable, true, "the servers of the cluster cannot be read now")
		}
		for _, s := range others {
			servers = append(servers, s.ID)
		}
	}
	sort.Strings(servers)
	fp.Servers = servers
	nodes, term, mapVersion, err := o.readFingerprintCatalog(ctx)
	if err != nil {
		return closureTopo{}, nil, err
	}
	fp.Term, fp.MapVersion, fp.Nodes = term, mapVersion, nodes
	type answer struct {
		server string
		list   []PreloadInstance
		err    error
	}
	out := make(chan answer, len(servers))
	for _, s := range servers {
		go func(s string) {
			l, ok, err := o.serverPreloadInstances(ctx, s)
			if err == nil && !ok {
				err = errors.New("this server cannot ask for the instances")
			}
			out <- answer{s, l, err}
		}(s)
	}
	byAddr := map[string]int{}
	for range servers {
		a := <-out
		if a.err != nil && lenient {
			continue // its groups are not found below and are skipped
		}
		if a.err != nil {
			return closureTopo{}, nil, stepError(closureGroup{Server: a.server}, a.err)
		}
		for _, i := range a.list {
			if i.Role == "primary" && i.Running && !i.Copying && i.Port != 0 {
				byAddr[fmt.Sprintf("%s:%d", a.server, i.Port)] = i.ID
			}
		}
	}
	var skipped []int32
	for _, nd := range nodes {
		if nd.Role != "primary" || !nd.Active {
			continue
		}
		id, ok := byAddr[fmt.Sprintf("%s:%d", nd.Host, nd.Port)]
		if !ok && lenient {
			skipped = append(skipped, nd.Group)
			continue
		}
		if !ok {
			return closureTopo{}, nil, closureErr(problem.LayoutChanged, true, "the catalog names %s:%d as the primary of group %d and no instance of that server runs as a primary there", nd.Host, nd.Port, nd.Group)
		}
		fp.Primaries = append(fp.Primaries, clonesnap.FPPrimary{Group: nd.Group, Server: nd.Host, Instance: id})
	}
	return closureTopo{FP: fp.Normalize()}, skipped, nil
}

// readFingerprintCatalog reads kingres.node, the catalog term and the map version from the system database.
func (o *Ops) readFingerprintCatalog(ctx context.Context) (nodes []clonesnap.FPNode, term, mapVersion int64, err error) {
	if o.Service == nil {
		return nil, 0, 0, errors.New("this server has no managed instance")
	}
	c, err := o.Service.ServiceConn(ctx, sysdb.Database)
	if err != nil {
		return nil, 0, 0, closureErr(problem.ServerUnreachable, true, "the service role cannot connect to the system database now")
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var has bool
	if err := c.QueryRow(ctx, `SELECT pg_catalog.to_regclass('kingres.node') IS NOT NULL`).Scan(&has); err != nil {
		return nil, 0, 0, err
	}
	if !has {
		return nil, 0, 0, closureErr(problem.Unprocessable, false, "the system database has no shard catalog, so the topology cannot be read")
	}
	rows, err := c.Query(ctx, `SELECT group_id::pg_catalog.int4, host::pg_catalog.text, port::pg_catalog.int4, role::pg_catalog.text, is_active FROM kingres.node`)
	if err != nil {
		return nil, 0, 0, err
	}
	for rows.Next() {
		var n clonesnap.FPNode
		if err := rows.Scan(&n.Group, &n.Host, &n.Port, &n.Role, &n.Active); err != nil {
			rows.Close()
			return nil, 0, 0, err
		}
		nodes = append(nodes, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, 0, err
	}
	if err := c.QueryRow(ctx, `SELECT coalesce((SELECT term FROM kingres.catalog_status), 0)::pg_catalog.int8, coalesce((SELECT version FROM kingres.map_version LIMIT 1), 0)::pg_catalog.int8`).Scan(&term, &mapVersion); err != nil {
		return nil, 0, 0, err
	}
	return nodes, term, mapVersion, nil
}

// closureBlockers lists what must not be unfinished while a database is closed (rule 6): a failover or a planned switchover, and, unless it is the closing task itself, a
// task of the layout set. A read of the task table.
func (o *Ops) closureBlockers(ctx context.Context, self int64, withLayout bool) ([]string, error) {
	var out []string
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, failoverUnfinishedSQL).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			out = append(out, "a failover or a planned switchover is not over")
		}
		if !withLayout {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT id, kind, input FROM kingres_cp.task WHERE state IN ('pending', 'running', 'paused') AND id <> $1`, self)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var kind string
			var in []byte
			if err := rows.Scan(&id, &kind, &in); err != nil {
				return err
			}
			if task.InLayoutSet(kind, json.RawMessage(in)) {
				out = append(out, fmt.Sprintf("task %d (%s) changes the layout", id, kind))
			}
		}
		return rows.Err()
	})
	return out, err
}

// ---------------------------------------------------------------- the engine

// closureInput is the task input of the tasks that close a database. Database is the database the task is about (the new name of a clone); Source, when set, is the
// database that is closed.
type closureInput struct {
	Database string `json:"database"`
	Source   string `json:"source,omitempty"`
	Nonce    string `json:"nonce"`
	Reason   string `json:"reason"`
}

func (in closureInput) closed() string {
	if in.Source != "" {
		return in.Source
	}
	return in.Database
}

// closureWatchEvery is the interval of the watch of a failover (one second, 8.3); a test shortens it.
var closureWatchEvery = time.Second

// closureEngine runs the phases of one closure.
type closureEngine struct {
	o      *Ops
	net    closureNet
	db     string
	task   int64
	nonce  string
	reason string
}

func (o *Ops) newClosureEngine(t task.Task) (*closureEngine, error) {
	in, err := inputOf[closureInput](t)
	if err != nil {
		return nil, err
	}
	if in.closed() == "" || !dbNameRE.MatchString(in.closed()) || protectedDB[in.closed()] || !nonceFormat(in.Nonce) {
		return nil, closureErr(problem.ValidationFailed, false, "the task input names no database that can be closed")
	}
	return &closureEngine{o: o, net: o.closureNet(), db: in.closed(), task: t.ID, nonce: in.Nonce, reason: in.Reason}, nil
}

func nonceFormat(n string) bool {
	_, ok := clonesnap.ParseStamp(clonesnap.StampPrefix + "1:" + n + ":0")
	return ok
}

// onGroups runs f on every group at once and waits for all; the error is the first of the groups (by group id) that is not a plain cancellation.
func onGroups(ctx context.Context, groups []closureGroup, f func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error)) (map[int32]clonesnap.StepResult, error) {
	res := make(map[int32]clonesnap.StepResult, len(groups))
	errs := make(map[int32]error, len(groups))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, g := range groups {
		wg.Add(1)
		go func(g closureGroup) {
			defer wg.Done()
			r, err := f(ctx, g)
			mu.Lock()
			res[g.Group], errs[g.Group] = r, stepError(g, err)
			mu.Unlock()
		}(g)
	}
	wg.Wait()
	ids := make([]int32, 0, len(groups))
	for _, g := range groups {
		ids = append(ids, g.Group)
	}
	sort.Slice(ids, func(a, b int) bool { return ids[a] < ids[b] })
	var cancelled error
	for _, id := range ids {
		if err := errs[id]; err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				cancelled = err
				continue
			}
			return res, err
		}
	}
	return res, cancelled
}

func (e *closureEngine) req(kind string, p clonesnap.StepParams) clonesnap.StepRequest {
	return clonesnap.StepRequest{Kind: kind, Database: e.db, Params: p}
}

// params are the parameters of a kind that names the closure and the group's original state.
func (e *closureEngine) params(g closureGroupRec) clonesnap.StepParams {
	lim := g.OrigLimit
	return clonesnap.StepParams{Task: e.task, Nonce: e.nonce, OrigLimit: &lim, Comment: g.OrigComment}
}

// Begin is "Record the closure" (the first of the steps that touch the database): it reads the topology and the original state of every group, refuses a database that is
// closed already, and writes the record. A second call of the same task finds its record and goes on.
func (e *closureEngine) Begin(ctx context.Context, maxClosed time.Duration) (*closureRecord, error) {
	o := e.o
	if rec, err := o.readClosure(ctx, e.db); err != nil {
		return nil, err
	} else if rec != nil {
		if rec.Task != e.task || rec.Nonce != e.nonce {
			return nil, closureErr(problem.DatabaseClosed, false, "the database is closed by task %d", rec.Task)
		}
		return rec, nil
	}
	blockers, err := o.closureBlockers(ctx, e.task, true)
	if err != nil {
		return nil, err
	}
	if len(blockers) > 0 {
		return nil, closureErr(problem.SourceBusy, false, "%s", strings.Join(blockers, "; "))
	}
	topo, err := e.net.Topology(ctx)
	if err != nil {
		return nil, err
	}
	groups := topo.groups()
	if len(groups) == 0 {
		return nil, closureErr(problem.LayoutChanged, true, "the catalog names no primary")
	}
	res, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return e.net.Step(ctx, g, e.req(clonesnap.StepInspect, clonesnap.StepParams{}))
	})
	if err != nil {
		return nil, err
	}
	rec := closureRecord{Database: e.db, Task: e.task, Reason: e.reason, Nonce: e.nonce, DeadlineAt: time.Now().Add(maxClosed), FP: topo.FP}
	for _, g := range groups {
		r := res[g.Group]
		switch {
		case !r.Exists:
			return nil, closureErr(problem.NotFound, false, "the database does not exist on group %d (server %s)", g.Group, g.Server)
		case r.Stamp != nil:
			return nil, closureErr(problem.DatabaseClosed, false, "the database carries the closure stamp of task %d on group %d: reopen it first", r.Stamp.Task, g.Group)
		}
		rec.Groups = append(rec.Groups, closureGroupRec{Group: g.Group, Instance: g.Instance, OrigLimit: r.ConnLimit, OrigAllow: r.AllowConn, OrigComment: r.Comment, State: clonesnap.GroupOpen})
	}
	ok, err := o.writeClosure(ctx, rec)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, closureErr(problem.DatabaseClosed, false, "the database was closed by another task just now")
	}
	return o.readClosure(ctx, e.db)
}

// recordOf reads the record of this closure; a task that finds none or another task's has nothing to continue.
func (e *closureEngine) recordOf(ctx context.Context) (*closureRecord, error) {
	rec, err := e.o.readClosure(ctx, e.db)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Task != e.task || rec.Nonce != e.nonce {
		return nil, closureErr(problem.InternalError, false, "the closure record of this task is not there")
	}
	return rec, nil
}

// checkTopology compares the topology now with the one of the record (the strict fingerprint, 8.3); a difference stops the task, which never carries on across a change.
func (e *closureEngine) checkTopology(ctx context.Context, rec *closureRecord) error {
	blockers, err := e.o.closureBlockers(ctx, e.task, false)
	if err != nil {
		return err
	}
	if len(blockers) > 0 {
		return closureErr(problem.LayoutChanged, true, "%s", strings.Join(blockers, "; "))
	}
	now, err := e.net.Topology(ctx)
	if err != nil {
		return err
	}
	if d := rec.FP.Diff(now.FP, true); len(d) > 0 {
		return closureErr(problem.LayoutChanged, true, "the topology changed since the closure began: %s", strings.Join(d, "; "))
	}
	return nil
}

// Door is phase A: the fingerprint is checked, then on every group at once the stamp, the limit 0 and the ending of the sessions.
func (e *closureEngine) Door(ctx context.Context) error {
	rec, err := e.recordOf(ctx)
	if err != nil {
		return err
	}
	if err := e.checkTopology(ctx, rec); err != nil {
		return err
	}
	groups := groupsOf(rec.FP)
	_, err = onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		gr, _ := rec.group(g.Group)
		r, err := e.net.Step(ctx, g, e.req(clonesnap.StepDoor, e.params(gr)))
		if err == nil {
			err = e.o.setGroupState(ctx, e.db, g.Group, clonesnap.GroupDoor)
		}
		return r, err
	})
	if err != nil {
		return err
	}
	return e.o.setClosureStage(ctx, e.db, clonesnap.StageDoor)
}

// Quiet is phase B: the prepared transactions of the extension are resolved through the instance of every group; one that is not the extension's stops the task and is
// named (it is never rolled back).
func (e *closureEngine) Quiet(ctx context.Context, wait time.Duration) error {
	rec, err := e.recordOf(ctx)
	if err != nil {
		return err
	}
	if err := e.checkTopology(ctx, rec); err != nil {
		return err
	}
	groups := groupsOf(rec.FP)
	res, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return e.net.Step(ctx, g, e.req(clonesnap.StepQuiet, clonesnap.StepParams{WaitSeconds: int(wait / time.Second)}))
	})
	if err != nil {
		return err
	}
	if err := inDoubt(res); err != nil {
		return err
	}
	for _, g := range groups {
		if err := e.o.setGroupState(ctx, e.db, g.Group, clonesnap.GroupQuiet); err != nil {
			return err
		}
	}
	return e.o.setClosureStage(ctx, e.db, clonesnap.StageQuiet)
}

// inDoubt returns the error of a prepared transaction that is not the extension's, or of one of its own that could not be resolved in the time given.
func inDoubt(res map[int32]clonesnap.StepResult) error {
	groups := make([]int32, 0, len(res))
	for g := range res {
		groups = append(groups, g)
	}
	sort.Slice(groups, func(a, b int) bool { return groups[a] < groups[b] })
	for _, g := range groups {
		for _, p := range res[g].Prepared {
			why := "a prepared transaction that is not one of the extension's (it is never rolled back)"
			if p.Ours {
				why = "a prepared transaction of the extension that could not be resolved in the time given"
			}
			return closureErr(problem.InDoubtTransactions, p.Ours, "group %d: %s: gid %q, owner %s, %d seconds old", g, why, p.GID, p.Owner, p.AgeSeconds)
		}
	}
	return nil
}

// Copy is phase C: it ends sessions and workers on every group until one round finds every group quiet (rule 3), records stage copying, runs copy on every group at once and
// watches for the deadline and for a failover. copy is the task's own statement; it is cancelled by its context when the watch trips, and the error then is the watch's.
// The points of the fault hook of the closure (fault.Hook.ClosurePoint; tests only).
const (
	faultClosureRecordAfter = "closure:record:after"
	faultClosureDoorAfter   = "closure:door:after"
	faultClosureQuietAfter  = "closure:quiet:after"
	faultClosureCopyBefore  = "closure:copy:before"
	faultClosureCopyAfter   = "closure:copy:after"
	faultClosureOpenBefore  = "closure:open:before"
)

func (e *closureEngine) Copy(ctx context.Context, quiet time.Duration, copy func(ctx context.Context, g closureGroup) error) error {
	rec, err := e.recordOf(ctx)
	if err != nil {
		return err
	}
	if err := e.checkTopology(ctx, rec); err != nil {
		return err
	}
	groups := groupsOf(rec.FP)
	until := time.Now().Add(quiet)
	for {
		round, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
			return e.net.Step(ctx, g, e.req(clonesnap.StepEnd, clonesnap.StepParams{}))
		})
		if err != nil {
			return err
		}
		if err := inDoubt(foreignOnly(round)); err != nil {
			return err
		}
		ok, notQuiet := clonesnap.CopyMayStart(round)
		if ok {
			break
		}
		if time.Now().After(until) {
			return closureErr(problem.ClosureDeadline, true, "the database was not quiet in %d seconds: %s", int(quiet/time.Second), describeNotQuiet(notQuiet))
		}
		// A prepared transaction of the extension is resolved by a session: step back to phase B for the groups that show one.
		var back []closureGroup
		for _, g := range groups {
			for _, p := range round[g.Group].Prepared {
				if p.Ours {
					back = append(back, g)
					break
				}
			}
		}
		if len(back) > 0 {
			if _, err := onGroups(ctx, back, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
				return e.net.Step(ctx, g, e.req(clonesnap.StepQuiet, clonesnap.StepParams{WaitSeconds: 1}))
			}); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	// The first look and the statement are not separated by anything that can be told apart: the stage is written after the round found every group quiet.
	if err := e.o.setClosureStage(ctx, e.db, clonesnap.StageCopying); err != nil {
		return err
	}
	for _, g := range groups {
		if err := e.o.setGroupState(ctx, e.db, g.Group, clonesnap.GroupCopying); err != nil {
			return err
		}
	}
	e.o.Fault.ClosurePoint(faultClosureCopyBefore)
	wctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		e.watch(wctx, rec.DeadlineAt, stop, cancel)
	}()
	_, cerr := onGroups(wctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return clonesnap.StepResult{}, copy(ctx, g)
	})
	close(stop)
	wg.Wait()
	if cause := context.Cause(wctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	if cerr != nil {
		return cerr
	}
	return e.o.setClosureStage(ctx, e.db, clonesnap.StageCopied)
}

func foreignOnly(round map[int32]clonesnap.StepResult) map[int32]clonesnap.StepResult {
	out := map[int32]clonesnap.StepResult{}
	for g, r := range round {
		r.Prepared = r.ForeignPrepared()
		out[g] = r
	}
	return out
}

func describeNotQuiet(m map[int32][]string) string {
	ids := make([]int32, 0, len(m))
	for g := range m {
		ids = append(ids, g)
	}
	sort.Slice(ids, func(a, b int) bool { return ids[a] < ids[b] })
	var parts []string
	for _, g := range ids {
		parts = append(parts, fmt.Sprintf("group %d has %s", g, strings.Join(m[g], ", ")))
	}
	return strings.Join(parts, "; ")
}

// watch looks every closureWatchEvery for a failover or a planned switchover and for the end of the time (the deadline of the record) while the copy runs; it cancels the
// copy with the reason as the cause (8.4).
func (e *closureEngine) watch(ctx context.Context, deadline time.Time, stop <-chan struct{}, cancel context.CancelCauseFunc) {
	t := time.NewTicker(closureWatchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-t.C:
		}
		// The record is the source of truth for the end of the time: a task that was resumed by another leader watches the same deadline.
		if rec, err := e.o.readClosure(ctx, e.db); err == nil && rec != nil && rec.Task == e.task {
			deadline = rec.DeadlineAt
		}
		if time.Now().After(deadline) {
			cancel(closureErr(problem.ClosureDeadline, true, "the copy passed the limit of the closed time and was cancelled; the source is open again"))
			return
		}
		if b, err := e.o.closureBlockers(ctx, e.task, false); err == nil && len(b) > 0 {
			cancel(closureErr(problem.LayoutChanged, true, "%s; the copy was cancelled and the source is open again", strings.Join(b, "; ")))
			return
		}
	}
}

// Reopen is phase D, from the record: on every group the original limit and comment go back and the state is read back; the row of a group goes when its database is open,
// the closure row with the last one. It finds the primary of each group in the topology now (a failover during the closure moved it), so it works after any event of 9.1.
// The reopening is idempotent: a database that is open already is read back and left.
func (e *closureEngine) Reopen(ctx context.Context) error {
	rec, err := e.o.readClosure(ctx, e.db)
	if err != nil || rec == nil {
		return err
	}
	if rec.Task != e.task || rec.Nonce != e.nonce {
		return closureErr(problem.DatabaseClosed, false, "the closure is the one of task %d", rec.Task)
	}
	return e.o.reopenRecord(ctx, e.net, *rec)
}

// reopenRecord puts a recorded closure back on every group (the one function that every path of 9.1 calls).
func (o *Ops) reopenRecord(ctx context.Context, net closureNet, rec closureRecord) error {
	if err := o.setClosureStage(ctx, rec.Database, clonesnap.StageOpening); err != nil {
		return err
	}
	topo, err := net.Topology(ctx)
	if err != nil {
		return err
	}
	primary := map[int32]closureGroup{}
	for _, g := range topo.groups() {
		primary[g.Group] = g
	}
	var failures []string
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, gr := range rec.Groups {
		wg.Add(1)
		go func(gr closureGroupRec) {
			defer wg.Done()
			fail := func(format string, a ...any) {
				mu.Lock()
				failures = append(failures, fmt.Sprintf("group %d: ", gr.Group)+fmt.Sprintf(format, a...))
				mu.Unlock()
			}
			g, ok := primary[gr.Group]
			if !ok {
				fail("no primary runs it now")
				return
			}
			lim := gr.OrigLimit
			r, err := net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepOpen, Database: rec.Database,
				Params: clonesnap.StepParams{Task: rec.Task, Nonce: rec.Nonce, OrigLimit: &lim, Comment: gr.OrigComment}})
			if err != nil {
				fail("%v", stepError(g, err))
				return
			}
			if r.Exists && (r.Stamp != nil || r.ConnLimit != gr.OrigLimit) {
				fail("the database is not open after the reopening (limit %d, stamp %v)", r.ConnLimit, r.Stamp != nil)
				return
			}
			if err := o.deleteClosureGroup(ctx, rec.Database, gr.Group); err != nil {
				fail("%v", err)
			}
		}(gr)
	}
	wg.Wait()
	if len(failures) > 0 {
		sort.Strings(failures)
		return closureErr(problem.ServerUnreachable, true, "the database could not be reopened on every group: %s", strings.Join(failures, "; "))
	}
	return o.deleteClosure(ctx, rec.Database)
}

// reopenStamped reopens a database that carries a closure stamp and has no record (the record was lost with the last rows of the system database, 9.1): the connection
// limit written in the stamp goes back and the comment is cleared (the original comment is lost only in this case).
func (o *Ops) reopenStamped(ctx context.Context, net closureNet, db string) (int, error) {
	topo, err := net.Topology(ctx)
	if err != nil {
		return 0, err
	}
	res, err := onGroups(ctx, topo.groups(), func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepInspect, Database: db})
	})
	if err != nil {
		return 0, err
	}
	stamped := 0
	for _, g := range topo.groups() {
		if res[g.Group].Stamp != nil {
			stamped++
		}
	}
	if stamped == 0 {
		return 0, nil
	}
	_, err = onGroups(ctx, topo.groups(), func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		s := res[g.Group].Stamp
		if s == nil {
			return clonesnap.StepResult{}, nil
		}
		lim := s.OrigLimit
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepOpen, Database: db, Params: clonesnap.StepParams{Task: s.Task, Nonce: s.Nonce, OrigLimit: &lim}})
	})
	return stamped, err
}

// ---------------------------------------------------------------- the steps of a closing task

// The names of the steps that every closing task starts with, and ends with the opening (10.2, steps 3 to 7).
const (
	stepClosureRecord = "Record the closure"
	stepClosureDoor   = "Close the door"
	stepClosureQuiet  = "Wait for quiet"
	stepClosureCopy   = "Copy the database"
	stepClosureOpen   = "Open the source"
)

// closureSteps are the steps of a task that closes its database, copies something and opens it again: the record, the door, the quiet, the copy (copy is the task's own)
// and the opening. Only the copy and the opening are not interruptible together: a cancel in phase A to C ends in phase D (8.4).
func (o *Ops) closureSteps(copy func(ctx context.Context, env *task.Env, g closureGroup) error) []task.Step {
	return []task.Step{
		{Name: stepClosureRecord, Run: func(ctx context.Context, env *task.Env) error {
			e, err := o.newClosureEngine(env.Task)
			if err != nil {
				return err
			}
			s, err := o.CloneSnapshotSettings(ctx)
			if err != nil {
				return err
			}
			if _, err = e.Begin(ctx, time.Duration(s.Clone.MaxClosedSeconds)*time.Second); err != nil {
				return err
			}
			o.Fault.ClosurePoint(faultClosureRecordAfter)
			return nil
		}},
		{Name: stepClosureDoor, Interruptible: true, Run: func(ctx context.Context, env *task.Env) error {
			e, err := o.newClosureEngine(env.Task)
			if err != nil {
				return err
			}
			if err := e.Door(ctx); err != nil {
				return err
			}
			o.Fault.ClosurePoint(faultClosureDoorAfter)
			return nil
		}},
		{Name: stepClosureQuiet, Interruptible: true, Run: func(ctx context.Context, env *task.Env) error {
			e, err := o.newClosureEngine(env.Task)
			if err != nil {
				return err
			}
			s, err := o.CloneSnapshotSettings(ctx)
			if err != nil {
				return err
			}
			if err := e.Quiet(ctx, time.Duration(s.Clone.QuietSeconds)*time.Second); err != nil {
				return err
			}
			o.Fault.ClosurePoint(faultClosureQuietAfter)
			return nil
		}},
		{Name: stepClosureCopy, Interruptible: true, Run: func(ctx context.Context, env *task.Env) error {
			e, err := o.newClosureEngine(env.Task)
			if err != nil {
				return err
			}
			s, err := o.CloneSnapshotSettings(ctx)
			if err != nil {
				return err
			}
			if err := e.Copy(ctx, time.Duration(s.Clone.QuietSeconds)*time.Second, func(ctx context.Context, g closureGroup) error { return copy(ctx, env, g) }); err != nil {
				return err
			}
			o.Fault.ClosurePoint(faultClosureCopyAfter)
			return nil
		}},
		{Name: stepClosureOpen, Run: func(ctx context.Context, env *task.Env) error {
			e, err := o.newClosureEngine(env.Task)
			if err != nil {
				return err
			}
			o.Fault.ClosurePoint(faultClosureOpenBefore)
			return e.Reopen(ctx)
		}},
	}
}

// closureOnFail is the OnFail hook of a closing task: it puts the database back from the record. Its error is only logged; the startup scan and reopenDatabase are the ways
// out when a server could not be reached.
func (o *Ops) closureOnFail(ctx context.Context, t task.Task) {
	e, err := o.newClosureEngine(t)
	if err != nil {
		return
	}
	if err := e.Reopen(context.WithoutCancel(ctx)); err != nil && o.Log != nil {
		o.Log.Error("a closed database could not be reopened after its task ended", "task", t.ID, "database", e.db, "error", err)
	}
}

// ---------------------------------------------------------------- database.reopen

// KindDatabaseReopen is the task that puts a closed database back (always allowed, rule 1).
const KindDatabaseReopen = task.KindDatabaseReopen

type reopenInput struct {
	Database string `json:"database"`
}

func (o *Ops) reopenDefinition() task.Definition {
	return task.Definition{
		Kind: KindDatabaseReopen,
		Steps: []task.Step{{Name: "Reopen the database", Run: func(ctx context.Context, env *task.Env) error {
			in, err := inputOf[reopenInput](env.Task)
			if err != nil || !dbNameRE.MatchString(in.Database) || protectedDB[in.Database] {
				return closureErr(problem.ValidationFailed, false, "the task input names no database that can be reopened")
			}
			return o.reopenDatabase(ctx, in.Database)
		}}},
	}
}

// reopenDatabase puts db back: from its record when it has one, else from the stamps on its groups.
func (o *Ops) reopenDatabase(ctx context.Context, db string) error {
	net := o.closureNet()
	rec, err := o.readClosure(ctx, db)
	if err != nil {
		return err
	}
	if rec != nil {
		return o.reopenRecord(ctx, net, *rec)
	}
	// A database that carries no stamp either is open already: nothing to put back.
	_, err = o.reopenStamped(ctx, net, db)
	return err
}

// ReopenDatabase is reopenDatabase (POST /databases/{name}/reopen): 409 closure_task_running when the task that closed the database is unfinished, 404 when the database
// is not closed (no record and no stamp), otherwise the task database.reopen.
func (o *Ops) ReopenDatabase(ctx context.Context, db, actor string) (task.Task, error) {
	if !dbNameRE.MatchString(db) || protectedDB[db] {
		return task.Task{}, problem.New(problem.NotFound, "The database is not closed.")
	}
	rec, err := o.readClosure(ctx, db)
	if err != nil {
		return task.Task{}, err
	}
	if rec != nil {
		active, err := o.taskIsActive(ctx, rec.Task)
		if err != nil {
			return task.Task{}, err
		}
		if active {
			return task.Task{}, problem.New(problem.ClosureTaskRunning, fmt.Sprintf("Task %d closed this database and is still alive; cancel it first.", rec.Task))
		}
	} else {
		topo, err := o.closureNet().Topology(ctx)
		if err != nil {
			return task.Task{}, err
		}
		res, err := onGroups(ctx, topo.groups(), func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
			return o.closureNet().Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepInspect, Database: db})
		})
		if err != nil {
			return task.Task{}, err
		}
		found := false
		for _, r := range res {
			found = found || r.Stamp != nil
		}
		if !found {
			return task.Task{}, problem.New(problem.NotFound, "The database is not closed.")
		}
	}
	return o.StartTask(ctx, KindDatabaseReopen, "database", db, reopenInput{Database: db}, actor)
}

// taskIsActive says whether a task is pending, running or paused; a task that is not in the table is not.
func (o *Ops) taskIsActive(ctx context.Context, id int64) (bool, error) {
	eng := o.Engine()
	if eng == nil {
		return false, problem.New(problem.ServiceUnavailable, "The task engine is not running yet.").WithRetryAfter(5)
	}
	t, err := eng.Get(ctx, id)
	if err != nil {
		if errors.Is(err, task.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return t.State == task.Pending || t.State == task.Running || t.State == task.Paused, nil
}

// ---------------------------------------------------------------- the startup scan

// ClosureScan is what the startup scan of a new leader found and did.
type ClosureScan struct {
	// Reopened are the databases whose closure task had ended and for which a reopen task was started.
	Reopened []string
	// Stale are the databases that carry a closure stamp on some group and have no record: they need reopenDatabase, and the alert databaseClosedStale.
	Stale []string
}

// ScanClosures is the startup scan of a leader (9.1): for each closure record whose task is not active it starts the task database.reopen, and it lists the databases that
// carry a stamp and have no record. It starts nothing when no record and no stamp exists, and changes no instance.
func (o *Ops) ScanClosures(ctx context.Context) (ClosureScan, error) {
	var out ClosureScan
	recs, err := o.listClosures(ctx)
	if err != nil {
		return out, err
	}
	have := map[string]bool{}
	for _, r := range recs {
		have[r.Database] = true
		active, err := o.taskIsActive(ctx, r.Task)
		if err != nil {
			return out, err
		}
		if active {
			continue
		}
		if _, err := o.ReopenDatabase(ctx, r.Database, "system"); err != nil {
			var pe *problem.Problem
			if errors.As(err, &pe) {
				continue // another reopen is running already
			}
			return out, err
		}
		out.Reopened = append(out.Reopened, r.Database)
	}
	topo, err := o.closureNet().Topology(ctx)
	if err != nil {
		return out, err
	}
	stale := map[string]bool{}
	var mu sync.Mutex
	if _, err := onGroups(ctx, topo.groups(), func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		r, err := o.closureNet().Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepStamps})
		mu.Lock()
		for _, s := range r.Stamped {
			if !have[s.Name] {
				stale[s.Name] = true
			}
		}
		mu.Unlock()
		return r, err
	}); err != nil {
		return out, err
	}
	for n := range stale {
		out.Stale = append(out.Stale, n)
	}
	sort.Strings(out.Stale)
	sort.Strings(out.Reopened)
	return out, nil
}

// AlertDatabaseClosedStale is the alert of a database that a closure left closed and that no task is putting back (phase 23, 9.1).
const AlertDatabaseClosedStale = "databaseClosedStale"

// AlertCloneOverDeadline is the alert of a closure that is past 80 percent of its time limit (clone.maxClosedSeconds, design 22): the task is still alive and the database is
// still closed, and the engine cancels the copy and reopens the database at the limit. It is raised for a clone, a snapshot and a going back alike.
const AlertCloneOverDeadline = "cloneOverDeadline"

// closureOverDeadlineShare is the part of the time limit after which the alert is raised.
const closureOverDeadlineShare = 0.8

// closureOverDeadline tells whether a closure that began at closedAt and must end by deadlineAt is past 80 percent of its time at now.
func closureOverDeadline(closedAt, deadlineAt, now time.Time) bool {
	total := deadlineAt.Sub(closedAt)
	if total <= 0 {
		return true
	}
	return float64(now.Sub(closedAt)) >= closureOverDeadlineShare*float64(total)
}

// CheckClosureAlerts is the startup scan of a leader (ScanClosures) followed by the alert: databaseClosedStale (warning, subject database:<name>) for each database that carries
// a stamp and has no record, and for each record whose task ended (the reopen task that the scan started clears it when it succeeds). It clears the alerts of databases that
// are open. It costs one read of the closure table when there is nothing to do.
func (o *Ops) CheckClosureAlerts(ctx context.Context, sink partsched.Alerts) error {
	scan, err := o.ScanClosures(ctx)
	if err != nil {
		return fmt.Errorf("the scan of the closures: %w", err)
	}
	want := map[string]string{}
	over := map[string]string{}
	for _, n := range scan.Stale {
		want[n] = "The database carries a closure stamp and no record: it was closed by a task whose record is lost. Reopen it (reopenDatabase)."
	}
	recs, err := o.listClosures(ctx)
	if err != nil {
		return err
	}
	for _, r := range recs {
		active, err := o.taskIsActive(ctx, r.Task)
		if err != nil {
			return err
		}
		if !active {
			want[r.Database] = fmt.Sprintf("The database is closed and task %d, which closed it, has ended. A task database.reopen puts it back; reopenDatabase does the same on request.", r.Task)
		} else if closureOverDeadline(r.ClosedAt, r.DeadlineAt, time.Now()) {
			over[r.Database] = fmt.Sprintf("The database has been closed for %s by task %d and the limit is %s (clone.maxClosedSeconds): the copy is cancelled and the database reopened at the limit.",
				time.Since(r.ClosedAt).Round(time.Second), r.Task, r.DeadlineAt.Sub(r.ClosedAt).Round(time.Second))
		}
	}
	first := o.syncClosureAlerts(ctx, sink, AlertCloneOverDeadline, over)
	open, err := sink.Open(ctx, []string{AlertDatabaseClosedStale})
	if err != nil {
		return err
	}
	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := sink.Raise(ctx, AlertDatabaseClosedStale, "warning", "database:"+api.SubjectEscape(n), want[n]); err != nil && first == nil {
			first = err
		}
	}
	for _, a := range open {
		name := api.SubjectUnescape(strings.TrimPrefix(a.Subject, "database:"))
		if _, ok := want[name]; ok {
			continue
		}
		if err := sink.Clear(ctx, a.Kind, a.Subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// syncClosureAlerts raises the alert of a kind for every database in want and clears the ones of that kind that are open for a database that is not in it. It returns the first
// error and goes on.
func (o *Ops) syncClosureAlerts(ctx context.Context, sink partsched.Alerts, kind string, want map[string]string) error {
	open, err := sink.Open(ctx, []string{kind})
	if err != nil {
		return err
	}
	var first error
	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := sink.Raise(ctx, kind, "warning", "database:"+api.SubjectEscape(n), want[n]); err != nil && first == nil {
			first = err
		}
	}
	for _, a := range open {
		name := api.SubjectUnescape(strings.TrimPrefix(a.Subject, "database:"))
		if _, ok := want[name]; ok {
			continue
		}
		if err := sink.Clear(ctx, a.Kind, a.Subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// AnnotateClosures sets the closure and the status closed on the databases that a task has closed (design 17.1). A server that is not the leader reads an empty table
// and the HTTP layer takes the leader's answer for these members.
func (o *Ops) AnnotateClosures(ctx context.Context, dbs []api.Database) {
	if len(dbs) == 0 || o.Service == nil {
		return
	}
	counts := o.SnapshotCounts(ctx)
	for i := range dbs {
		dbs[i].SnapshotCount = counts[dbs[i].Name]
	}
	recs, err := o.listClosures(ctx)
	if err != nil || len(recs) == 0 {
		return
	}
	by := map[string]closureRecord{}
	for _, r := range recs {
		by[r.Database] = r
	}
	for i := range dbs {
		if r, ok := by[dbs[i].Name]; ok {
			dbs[i].Status = "closed"
			dbs[i].Closure = &api.DatabaseClosure{TaskID: r.Task, Reason: r.Reason, Stage: r.Stage, ClosedAt: api.Time(r.ClosedAt), DeadlineAt: api.Time(r.DeadlineAt)}
		}
	}
}
