// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The task database.clone (phase 23, design section 10): a database is copied by its files on every group, under a closure of the source, and the copy is made new (the
// steps N1 to N12 of 7.6) and given the final name. The closure steps are the engine's (closureSteps); the steps after the opening of the source are this file's.

// KindDatabaseClone is the task kind of a clone.
const KindDatabaseClone = task.KindDatabaseClone

// The names of the steps of database.clone (10.2); the steps 3 to 7 are those of closureSteps.
const (
	stepCloneCheck   = "Check the request"
	stepClonePlan    = "Plan the copy"
	stepCloneSnap    = "Copy the snapshot"
	stepCloneCopies  = "Check the copies"
	stepCloneNew     = "Make the copy new"
	stepCloneRename  = "Take the final name and check again"
	stepCloneOpen    = "Open the database"
	stepCloneFinish  = "Finish"
	cloneCommitStart = "clone-committed:"
)

func cloneCommitMark(priv string) string { return cloneCommitStart + priv }

// cloneChoice is the strategy of one primary instance, from the plan that the request was confirmed with.
type cloneChoice struct {
	Group    int32  `json:"group"`
	Server   string `json:"server"`
	Instance int    `json:"instance"`
	Strategy string `json:"strategy"`
	Method   string `json:"method,omitempty"`
}

// cloneInput is the input of database.clone. The embedded closure input names the new database (Database), the source (Source), the nonce and the reason.
type cloneInput struct {
	closureInput
	Mode          string        `json:"mode"`
	Owner         string        `json:"owner"`
	CopyGrants    bool          `json:"copyGrants"`
	CopySettings  bool          `json:"copySettings"`
	ConnLimit     *int          `json:"connectionLimit,omitempty"`
	Choices       []cloneChoice `json:"choices"`
	Servers       []string      `json:"servers,omitempty"`
	Actor         string        `json:"actor"`
	ExpectedClose int           `json:"expectedClosedSecondsMax,omitempty"`
	// Snapshot is the id of the snapshot of a clone from a snapshot (12.5), 0 for a clone of the live database. The name of this field is the one the exclusion rules read
	// (5.4): a delete of the snapshot is refused while the clone runs.
	Snapshot int64 `json:"snapshot,omitempty"`
}

// private is the name of the private copy: the id of the task and the nonce.
func (in cloneInput) private(id int64) string {
	return importdb.ClonePrefix + strconv.FormatInt(id, 10) + "_" + in.Nonce
}

func (in cloneInput) choice(server string, instance int) (cloneChoice, bool) {
	for _, c := range in.Choices {
		if c.Server == server && c.Instance == instance {
			return c, true
		}
	}
	return cloneChoice{}, false
}

func (o *Ops) cloneDefinition() task.Definition {
	steps := []task.Step{
		{Name: stepCloneCheck, Run: o.cloneStepCheck},
		{Name: stepClonePlan, Run: o.cloneStepPlan},
		{Name: stepCloneSnap, Interruptible: true, Run: o.cloneStepCopySnapshot},
	}
	// A clone from a snapshot closes nothing: the five steps of the closure do nothing for it, and the copy is the step above (12.5).
	cs := o.closureSteps(o.cloneCopy)
	for _, s := range cs[:4] {
		steps = append(steps, skipForSnapshotClone(s))
	}
	steps = append(steps, skipForSnapshotClone(task.Step{Name: stepClosureOpen, Run: o.cloneStepOpenSource}))
	steps = append(steps,
		task.Step{Name: stepCloneCopies, Interruptible: true, Run: o.cloneStepCheckCopies},
		task.Step{Name: stepCloneNew, Interruptible: true, Run: o.cloneStepMakeNew},
		task.Step{Name: stepCloneRename, Run: o.cloneStepRename},
		task.Step{Name: stepCloneOpen, Run: o.cloneStepOpen},
		task.Step{Name: stepCloneFinish, Run: o.cloneStepFinish},
	)
	return task.Definition{
		Kind:  KindDatabaseClone,
		Steps: steps,
		OnFail: func(ctx context.Context, t task.Task) {
			o.cloneOnFail(ctx, t)
		},
		// The task is cancellable until the opening (10.2 step 11): the commit mark is the point of no return.
		Cancellable: func(t task.Task) bool { return !cloneCommitted(t) },
		Committed:   cloneCommittedNote,
	}
}

// skipForSnapshotClone makes a step of the closure do nothing when the task is a clone from a snapshot.
func skipForSnapshotClone(s task.Step) task.Step {
	run := s.Run
	s.Run = func(ctx context.Context, env *task.Env) error {
		if in, err := inputOf[cloneInput](env.Task); err == nil && in.Snapshot != 0 {
			return nil
		}
		return run(ctx, env)
	}
	return s
}

func cloneCommitted(t task.Task) bool {
	in, err := inputOf[cloneInput](t)
	if err != nil {
		return false
	}
	return t.Mark == cloneCommitMark(in.private(t.ID)) || t.Mark == task.MarkUnreadable
}

func cloneCommittedNote(t task.Task) (string, bool) {
	if !cloneCommitted(t) {
		return "", false
	}
	in, _ := inputOf[cloneInput](t)
	state := " is committed and not finished;"
	if t.Mark == task.MarkUnreadable {
		state = " may be committed (the task store could not be read) and is not finished;"
	}
	return "Resume the task to finish it, or cancel it to give it up. The clone " + in.Database + state + " nothing is undone.", true
}

// ---------------------------------------------------------------- the request and the plan (steps 1 and 2)

func (o *Ops) cloneInputOf(env *task.Env) (cloneInput, error) {
	in, err := inputOf[cloneInput](env.Task)
	if err != nil {
		return in, err
	}
	if !dbNameRE.MatchString(in.Source) || protectedDB[in.Source] || !dbNameRE.MatchString(in.Database) || protectedDB[in.Database] || importdb.HasPrefix(in.Database) || !nonceFormat(in.Nonce) || in.Source == in.Database {
		return in, closureErr(problem.ValidationFailed, false, "the task input names no database that can be cloned")
	}
	return in, nil
}

// cloneStepCheck is "Check the request": the checks of 10.1 again, because the world may have changed since the request was made.
func (o *Ops) cloneStepCheck(ctx context.Context, env *task.Env) error {
	in, err := o.cloneInputOf(env)
	if err != nil {
		return err
	}
	if in.Mode != clonesnap.ModeData && in.Mode != clonesnap.ModeStructure {
		return closureErr(problem.ValidationFailed, false, "the mode of the clone is not data or structure")
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return err
	}
	if !s.Clone.Enabled {
		return closureErr(problem.CloneSnapshotDisabled, false, "clone is turned off")
	}
	names, err := o.databaseNames(ctx)
	if err != nil {
		return err
	}
	src, dst := false, false
	for _, n := range names {
		src = src || n == in.Source
		dst = dst || n == in.Database
	}
	if !src {
		return closureErr(problem.NotFound, false, "the database %s does not exist", in.Source)
	}
	if dst && !o.cloneResumed(ctx, env.Task.ID) {
		return closureErr(problem.AlreadyExists, false, "the database %s exists", in.Database)
	}
	if in.Snapshot != 0 {
		// The live database is not touched by a clone from a snapshot, so a closure of it does not matter; the snapshot must be there (the checks of its readiness are the next step's).
		if _, err := o.goBackRowOf(ctx, in.Source, in.Snapshot); err != nil {
			return err
		}
	} else if rec, err := o.readClosure(ctx, in.Source); err != nil {
		return err
	} else if rec != nil && rec.Task != env.Task.ID {
		return closureErr(problem.DatabaseClosed, false, "the database is closed by task %d", rec.Task)
	}
	if len(in.Choices) == 0 {
		return closureErr(problem.ValidationFailed, false, "the task carries no plan")
	}
	return nil
}

// cloneResumed says whether the row of this task is in db_clone: a task that was resumed finds its own target (the clone may have taken its name already).
func (o *Ops) cloneResumed(ctx context.Context, id int64) bool {
	var n int
	_ = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*)::int FROM kingres_cp.db_clone WHERE task_id = $1`, id).Scan(&n)
	})
	return n > 0
}

// cloneStepPlan is "Plan the copy": the row of db_clone, with the plan that the request was confirmed with.
func (o *Ops) cloneStepPlan(ctx context.Context, env *task.Env) error {
	in, err := o.cloneInputOf(env)
	if err != nil {
		return err
	}
	facts, _ := json.Marshal(map[string]any{"choices": in.Choices})
	err = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.db_clone (source_name, target_name, mode, strategy, state, task_id, created_by, source_snapshot)
			SELECT $1, $2, $3, $4::jsonb, 'running', $5, $6, NULLIF($7::bigint, 0) WHERE NOT EXISTS (SELECT 1 FROM kingres_cp.db_clone WHERE task_id = $5)`,
			in.Source, in.Database, in.Mode, string(facts), env.Task.ID, in.Actor, in.Snapshot)
		return err
	})
	if err != nil {
		return err
	}
	return env.SetDetail(ctx, fmt.Sprintf("%d groups, private copy %s", len(in.Choices), in.private(env.Task.ID)))
}

// ---------------------------------------------------------------- the facts of the clone (db_clone.strategy)

func (o *Ops) cloneFact(ctx context.Context, id int64, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.db_clone SET strategy = strategy || pg_catalog.jsonb_build_object($2::text, $3::jsonb) WHERE task_id = $1`, id, key, string(b))
		return err
	})
}

func (o *Ops) cloneFacts(ctx context.Context, id int64) (map[string]json.RawMessage, error) {
	var raw []byte
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT strategy FROM kingres_cp.db_clone WHERE task_id = $1`, id).Scan(&raw)
	})
	if err != nil {
		return nil, err
	}
	m := map[string]json.RawMessage{}
	return m, json.Unmarshal(raw, &m)
}

func factKey(kind string, group int32) string { return kind + "." + strconv.Itoa(int(group)) }

// ---------------------------------------------------------------- the copy (step 6)

// cloneCopy is the copy of one group during phase C: it reads the size and the catalog of the source (the figures of N2), then runs the copy on the instance. A copy that is
// cancelled (the watch, a cancel of the task) is also cancelled on the instance by name.
func (o *Ops) cloneCopy(ctx context.Context, env *task.Env, g closureGroup) error {
	in, err := o.cloneInputOf(env)
	if err != nil {
		return err
	}
	ch, ok := in.choice(g.Server, g.Instance)
	if !ok {
		return closureErr(problem.LayoutChanged, true, "the plan has no strategy for instance %d of server %s", g.Instance, g.Server)
	}
	net := o.closureNet()
	priv := in.private(env.Task.ID)
	src, err := net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepInspect, Database: in.Source})
	if err != nil {
		return err
	}
	cat, err := net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepCatalog, Database: in.Source})
	if err != nil {
		return err
	}
	if err := o.cloneFact(ctx, env.Task.ID, factKey("size", g.Group), src.Size); err != nil {
		return err
	}
	if err := o.cloneFact(ctx, env.Task.ID, factKey("nodes", g.Group), cat.Nodes); err != nil {
		return err
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return err
	}
	_, err = net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepCopy, Database: in.Source,
		Params: clonesnap.StepParams{Private: priv, Strategy: ch.Strategy, Method: ch.Method, WaitSeconds: s.Clone.QuietSeconds}})
	if err != nil && ctx.Err() != nil {
		// The statement may still run on the instance: it is cancelled by the name of the private copy (8.4).
		_, _ = net.Step(context.WithoutCancel(ctx), g, clonesnap.StepRequest{Kind: clonesnap.StepCancelCopy, Database: in.Source, Params: clonesnap.StepParams{Private: priv}})
	}
	return err
}

// ---------------------------------------------------------------- the copy of a snapshot (12.5)

// cloneStepCopySnapshot is "Copy the snapshot", the step of a clone from a snapshot that takes the place of the closure: nothing is closed, the live database is not touched,
// and on every group CREATE DATABASE <private> TEMPLATE <the snapshot> makes the private copy. Before it the snapshot is checked as a going back checks it (it is ready and is
// there on every group, the cluster is as it was, it has no ledger), and the topology is kept as the fingerprint that the later steps compare with.
func (o *Ops) cloneStepCopySnapshot(ctx context.Context, env *task.Env) error {
	in, err := o.cloneInputOf(env)
	if err != nil {
		return err
	}
	if in.Snapshot == 0 {
		return nil
	}
	row, err := o.goBackRowOf(ctx, in.Source, in.Snapshot)
	if err != nil {
		return err
	}
	net := o.closureNet()
	topo, err := net.Topology(ctx)
	if err != nil {
		return err
	}
	groups := topo.groups()
	if ok, d := o.snapshotReadyCheck(ctx, net, groups, row); !ok {
		return closureErr(problem.SnapshotNotReady, false, "%s", d)
	}
	if ok, d := snapshotTopologyCheck(row, topo); !ok {
		return closureErr(problem.TopologyChanged, false, "%s", d)
	}
	if _, has := row.Settings.Extensions[extguard.Ledger]; has {
		return closureErr(problem.LedgerInUse, false, "the snapshot has the ledger extension; a clone from it is refused")
	}
	facts, err := o.cloneFacts(ctx, env.Task.ID)
	if err != nil {
		return err
	}
	if _, ok := facts["fingerprint"]; !ok {
		if err := o.cloneFact(ctx, env.Task.ID, "fingerprint", topo.FP); err != nil {
			return err
		}
	}
	started := time.Now()
	if _, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return clonesnap.StepResult{}, o.cloneCopySnapshot(ctx, env, in, row, g)
	}); err != nil {
		return err
	}
	return env.SetDetail(ctx, fmt.Sprintf("the copy %s of snapshot %d was made on %d groups in %s", in.private(env.Task.ID), in.Snapshot, len(groups), time.Since(started).Round(time.Millisecond)))
}

// cloneCopySnapshot is the copy of one group: the figures of N2 (the size of the snapshot, the catalog of the live database, which the unchanged topology makes the catalog of
// the copy), then the copy. A copy that is cancelled is also cancelled on the instance by name. The copy stays connectable by the service role (the steps that make it new act
// in it), with the connection limit 0.
func (o *Ops) cloneCopySnapshot(ctx context.Context, env *task.Env, in cloneInput, row goBackRow, g closureGroup) error {
	ch, ok := in.choice(g.Server, g.Instance)
	if !ok {
		return closureErr(problem.LayoutChanged, true, "the plan has no strategy for instance %d of server %s", g.Instance, g.Server)
	}
	net := o.closureNet()
	priv := in.private(env.Task.ID)
	snap, err := net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepInspect, Database: row.Physical})
	if err != nil {
		return err
	}
	cat, err := net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepCatalog, Database: in.Source})
	if err != nil {
		return err
	}
	if err := o.cloneFact(ctx, env.Task.ID, factKey("size", g.Group), snap.Size); err != nil {
		return err
	}
	if err := o.cloneFact(ctx, env.Task.ID, factKey("nodes", g.Group), cat.Nodes); err != nil {
		return err
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return err
	}
	_, err = net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepCopy, Database: row.Physical,
		Params: clonesnap.StepParams{Private: priv, Strategy: ch.Strategy, Method: ch.Method, WaitSeconds: s.Clone.QuietSeconds, FromSnapshot: true, Connectable: true}})
	if err != nil && ctx.Err() != nil {
		_, _ = net.Step(context.WithoutCancel(ctx), g, clonesnap.StepRequest{Kind: clonesnap.StepCancelCopy, Database: row.Physical, Params: clonesnap.StepParams{Private: priv}})
	}
	return err
}

// snapshotRegistry is the registry row that was recorded with a snapshot (the sharding, the buckets, the durability, the ledger mode and the approximate aggregates), as JSON.
func (o *Ops) snapshotRegistry(ctx context.Context, id int64) (string, error) {
	var raw []byte
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT settings -> 'registry' FROM kingres_cp.db_snapshot WHERE id = $1`, id).Scan(&raw)
	})
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return "", closureErr(problem.Unprocessable, false, "the snapshot has no recorded settings of the database")
	}
	return string(raw), nil
}

// cloneStepOpenSource is "Open the source" (phase D) of a clone: the fingerprint of the closure is kept for the steps after it, and the closed time is recorded.
func (o *Ops) cloneStepOpenSource(ctx context.Context, env *task.Env) error {
	e, err := o.newClosureEngine(env.Task)
	if err != nil {
		return err
	}
	if rec, err := o.readClosure(ctx, e.db); err != nil {
		return err
	} else if rec != nil && rec.Task == e.task {
		o.Fault.ClosurePoint(faultClosureOpenBefore)
		if err := o.cloneFact(ctx, env.Task.ID, "fingerprint", rec.FP); err != nil {
			return err
		}
		if err := e.Reopen(ctx); err != nil {
			return err
		}
		ms := int(time.Since(rec.ClosedAt) / time.Millisecond)
		return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE kingres_cp.db_clone SET closed_ms = $2 WHERE task_id = $1`, env.Task.ID, ms)
			return err
		})
	}
	return nil // the source was opened by an earlier run of this step
}

// ---------------------------------------------------------------- check the copies (step 8, N1 and N2)

func (o *Ops) cloneStepCheckCopies(ctx context.Context, env *task.Env) error {
	in, err := o.cloneInputOf(env)
	if err != nil {
		return err
	}
	priv := in.private(env.Task.ID)
	facts, err := o.cloneFacts(ctx, env.Task.ID)
	if err != nil {
		return err
	}
	net := o.closureNet()
	groups, err := o.cloneGroups(ctx, net, facts)
	if err != nil {
		return err
	}
	marker := importdb.Marker(priv)
	res, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		r, err := net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepInspect, Database: priv, Params: clonesnap.StepParams{WithProps: true}})
		if err != nil {
			return r, err
		}
		cat, err := net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepCatalog, Database: priv})
		r.Nodes, r.HasCatalog = cat.Nodes, cat.HasCatalog
		return r, err
	})
	if err != nil {
		return err
	}
	for _, g := range groups {
		r := res[g.Group]
		switch {
		case !r.Exists:
			return closureErr(problem.Unprocessable, false, "the private copy does not exist on group %d (server %s)", g.Group, g.Server)
		case r.Comment == nil || *r.Comment != marker || !r.Marked:
			return closureErr(problem.Unprocessable, false, "the private copy on group %d does not carry the marker of this task", g.Group)
		case r.ConnLimit != 0:
			return closureErr(problem.Unprocessable, false, "the private copy on group %d accepts clients", g.Group)
		}
		var want int64
		if raw, ok := facts[factKey("size", g.Group)]; ok {
			_ = json.Unmarshal(raw, &want)
		}
		if !sizesAgree(want, r.Size) {
			return closureErr(problem.Unprocessable, false, "the private copy on group %d is %d bytes and the source was %d: a copy that differs by more than 1 percent is not trusted", g.Group, r.Size, want)
		}
		var srcNodes []clonesnap.CatalogNode
		if raw, ok := facts[factKey("nodes", g.Group)]; ok {
			_ = json.Unmarshal(raw, &srcNodes)
		}
		if d := nodeDifferences(srcNodes, r.Nodes); len(d) > 0 {
			return closureErr(problem.Unprocessable, false, "the catalog of the copy on group %d differs from the source's at the closure: %s", g.Group, strings.Join(d, "; "))
		}
	}
	return env.SetDetail(ctx, fmt.Sprintf("%d private copies checked", len(groups)))
}

// sizesAgree is the plausibility check of N2: a copy that is more than 1 percent smaller or larger than its source (plus a megabyte, for the forks that a strategy does not
// copy) is a failure. It is not a verification of content.
func sizesAgree(source, copy int64) bool {
	if source <= 0 {
		return copy >= 0
	}
	tol := source/100 + 1<<20
	d := copy - source
	if d < 0 {
		d = -d
	}
	return d <= tol
}

func nodeDifferences(a, b []clonesnap.CatalogNode) []string {
	key := func(n clonesnap.CatalogNode) string {
		return fmt.Sprintf("%s:%d %s active=%v", n.Host, n.Port, n.Role, n.Active)
	}
	have := map[string]int{}
	for _, n := range a {
		have[key(n)]++
	}
	var out []string
	for _, n := range b {
		if have[key(n)] == 0 {
			out = append(out, "extra "+key(n))
			continue
		}
		have[key(n)]--
	}
	for k, c := range have {
		if c > 0 {
			out = append(out, "missing "+k)
		}
	}
	sort.Strings(out)
	return out
}

// cloneGroups is the primary of each group now, after the topology is compared with the fingerprint of the closure (8.3): a difference ends the task with layout_changed
// (the private copies are removed by the hook).
func (o *Ops) cloneGroups(ctx context.Context, net closureNet, facts map[string]json.RawMessage) ([]closureGroup, error) {
	now, err := net.Topology(ctx)
	if err != nil {
		return nil, err
	}
	if raw, ok := facts["fingerprint"]; ok {
		var fp clonesnap.Fingerprint
		if err := json.Unmarshal(raw, &fp); err == nil {
			if d := fp.Diff(now.FP, true); len(d) > 0 {
				return nil, closureErr(problem.LayoutChanged, true, "the topology changed since the closure: %s", strings.Join(d, "; "))
			}
		}
	}
	return now.groups(), nil
}

// ---------------------------------------------------------------- make the copy new (step 9, N3 to N11)

// cloneStepMakeNew is "Make the copy new": the steps of 7.6 that act in the private copy. Each is idempotent. The details of the sub-steps are the detail of the task.
func (o *Ops) cloneStepMakeNew(ctx context.Context, env *task.Env) error {
	in, err := o.cloneInputOf(env)
	if err != nil {
		return err
	}
	priv := in.private(env.Task.ID)
	var done []string
	say := func(s string) { done = append(done, s); _ = env.SetDetail(ctx, strings.Join(done, "; ")) }
	if o.Service == nil {
		return errors.New("this server has no managed instance")
	}
	// N10: the ledger is refused (7.4), checked once more here.
	c, err := o.Service.ServiceConn(ctx, priv)
	if err != nil {
		return closureErr(problem.ServerUnreachable, true, "the service role cannot connect to the private copy now")
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if info, err := extPresent(ctx, c, extguard.Ledger); err != nil {
		return err
	} else if info.Present {
		return closureErr(problem.LedgerInUse, false, "the database has the ledger extension; a clone of it is refused")
	}
	say("N10 no ledger")
	shard, err := extPresent(ctx, c, extguard.Shard)
	if err != nil {
		return err
	}
	if shard.Present {
		// N4: the clone gets a secret of its own (7.3).
		if _, err := c.Exec(ctx, `SELECT kingres.rotate_secret()`); err != nil {
			return closureErr(problem.Unprocessable, true, "the secret of the copy could not be renewed: %v", firstSentence(err))
		}
		say("N4 new secret")
	}
	// N6: every policy of time partitioning is switched off, through the extension's own function.
	if tp, err := extPresent(ctx, c, extguard.Timepart); err != nil {
		return err
	} else if tp.Present {
		var n int
		if err := c.QueryRow(ctx, `SELECT count(kingres.timepart_set_policy((pg_catalog.quote_ident(schema_name) || '.' || pg_catalog.quote_ident(table_name))::pg_catalog.regclass, partition_every, create_ahead, retention,
				retention_action, columnar_after, columnar_sort, columnar_options, timezone, run_every, false))::pg_catalog.int4 FROM kingres.timepart_policy_data WHERE enabled`).Scan(&n); err != nil {
			return closureErr(problem.Unprocessable, true, "the policies of time partitioning could not be switched off: %v", firstSentence(err))
		}
		say(fmt.Sprintf("N6 %d policies off", n))
	}
	// N7: the table snapshots of the source are dropped, one table at a time (a cascading drop is refused by the extension).
	if n, err := dropSnapshotSchema(ctx, c); err != nil {
		return err
	} else if n > 0 {
		say(fmt.Sprintf("N7 %d table snapshots dropped", n))
	}
	// N9: the database properties of 7.2, on every group.
	net := o.closureNet()
	facts, err := o.cloneFacts(ctx, env.Task.ID)
	if err != nil {
		return err
	}
	groups, err := o.cloneGroups(ctx, net, facts)
	if err != nil {
		return err
	}
	props, err := o.cloneProps(ctx, net, groups, in)
	if err != nil {
		return err
	}
	if _, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepProps, Database: priv, Params: clonesnap.StepParams{Private: priv, Props: props}})
	}); err != nil {
		return err
	}
	say("N9 properties")
	if in.Mode == clonesnap.ModeStructure {
		if err := o.emptyClone(ctx, net, groups, priv, say); err != nil {
			return err
		}
	}
	// N11: the catalog of the private database against the system database, and the cluster check (R27).
	if err := o.checkImportCatalog(ctx, priv); err != nil {
		return err
	}
	if shard.Present {
		var rows int
		if err := c.QueryRow(ctx, `SELECT count(*)::pg_catalog.int4 FROM kingres.check_cluster()`).Scan(&rows); err != nil {
			return closureErr(problem.Unprocessable, true, "check_cluster could not be run in the copy: %v", firstSentence(err))
		}
		if rows > 0 {
			return closureErr(problem.Unprocessable, false, "check_cluster reports %d findings in the copy", rows)
		}
	}
	say("N11 catalog checked")
	return nil
}

// dropSnapshotSchema drops the tables of the schema kingres_snapshot of the copy, then the schema (N7). Nothing to do when there is none.
func dropSnapshotSchema(ctx context.Context, c *pgx.Conn) (int, error) {
	var exists bool
	if err := c.QueryRow(ctx, `SELECT pg_catalog.to_regnamespace('kingres_snapshot') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return 0, err
	}
	rows, err := c.Query(ctx, `SELECT pg_catalog.quote_ident(c.relname) FROM pg_catalog.pg_class c WHERE c.relnamespace = 'kingres_snapshot'::pg_catalog.regnamespace AND c.relkind IN ('r', 'p') AND NOT c.relispartition ORDER BY c.oid`)
	if err != nil {
		return 0, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return 0, err
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, n := range names {
		if _, err := c.Exec(ctx, "DROP TABLE kingres_snapshot."+n); err != nil {
			return 0, closureErr(problem.Unprocessable, true, "a table snapshot of the source could not be dropped in the copy: %v", firstSentence(err))
		}
	}
	if _, err := c.Exec(ctx, "DROP SCHEMA kingres_snapshot"); err != nil {
		return 0, closureErr(problem.Unprocessable, true, "the schema of the table snapshots could not be dropped in the copy: %v", firstSentence(err))
	}
	return len(names), nil
}

// cloneProps reads the properties of the source (7.2) from the primary of its first group (every group has the same database-level properties: they are made by the same
// statements on every server) and makes the properties that the copy gets before its opening. The owner and the connection limit are put at the opening.
func (o *Ops) cloneProps(ctx context.Context, net closureNet, groups []closureGroup, in cloneInput) (*clonesnap.Props, error) {
	r, err := net.Step(ctx, groups[0], clonesnap.StepRequest{Kind: clonesnap.StepInspect, Database: in.Source, Params: clonesnap.StepParams{WithProps: true}})
	if err != nil {
		return nil, err
	}
	p := &clonesnap.Props{}
	if in.CopyGrants {
		p.Grants = r.Grants
	}
	if in.CopySettings {
		p.Settings = r.Settings
	}
	if r.Comment != nil {
		if _, ok := clonesnap.ParseStamp(*r.Comment); !ok {
			p.Comment = r.Comment
		}
	}
	// The durability of the source (R4) is on the copy whatever the request says about the other settings.
	var level string
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		if in.Snapshot != 0 {
			// The durability of a clone from a snapshot is the one recorded with the snapshot.
			return tx.QueryRow(ctx, `SELECT settings -> 'registry' ->> 'durability' FROM kingres_cp.db_snapshot WHERE id = $1`, in.Snapshot).Scan(&level)
		}
		return tx.QueryRow(ctx, `SELECT durability FROM kingres_cp.database_setting WHERE database_name = $1`, in.Source).Scan(&level)
	}); err == nil {
		if guc, ok := durabilityGUC[level]; ok {
			have := false
			for _, s := range p.Settings {
				have = have || (s.Role == "" && s.Name == "synchronous_commit")
			}
			if !have {
				p.Settings = append(p.Settings, clonesnap.Setting{Name: "synchronous_commit", Value: guc})
			}
		}
	}
	return p, nil
}

// ---------------------------------------------------------------- the final name (step 10)

// cloneStepRename is "Take the final name and check again": the registry row first, then the rename on every group, then the catalog check again. Any failure puts the
// names back and removes the registry row; the task fails, retryable (R27).
func (o *Ops) cloneStepRename(ctx context.Context, env *task.Env) error {
	in, err := o.cloneInputOf(env)
	if err != nil {
		return err
	}
	priv := in.private(env.Task.ID)
	if env.Task.Mark == cloneCommitMark(priv) {
		return nil // committed: the next step goes forward
	}
	net := o.closureNet()
	facts, err := o.cloneFacts(ctx, env.Task.ID)
	if err != nil {
		return err
	}
	groups, err := o.cloneGroups(ctx, net, facts)
	if err != nil {
		return err
	}
	if blockers, err := o.closureBlockers(ctx, env.Task.ID, false); err != nil {
		return err
	} else if len(blockers) > 0 {
		return closureErr(problem.LayoutChanged, true, "%s", strings.Join(blockers, "; "))
	}
	if err := o.recordClonedSettings(ctx, in); err != nil {
		return err
	}
	revert := func() string {
		bg := context.WithoutCancel(ctx)
		if got, rerr := env.ReadMark(bg); rerr != nil || got == cloneCommitMark(priv) {
			return importMaybeCommittedNote
		}
		o.cloneBack(bg, net, in, priv)
		_ = o.unrecordClonedSettings(bg, in)
		return "; the private name was put back"
	}
	_, err = onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepRename, Database: priv, Params: clonesnap.StepParams{To: in.Database, Direction: clonesnap.RenameTake}})
	})
	if err != nil {
		return fmt.Errorf("%w%s", err, revert())
	}
	// A failover that started after the first check and before the last rename: the catalog is checked again, and the names are put back on a difference (R27).
	if err := o.recheckImportCatalog(ctx, in.Database, o.serversButThis(in.Servers), revert); err != nil {
		return err
	}
	return env.SetDetail(ctx, "every group has the final name")
}

// cloneBack puts the final name back to the private one on every group where the database carries the marker (an opened database is never put back), and is the part of
// the failure path of the rename.
func (o *Ops) cloneBack(ctx context.Context, net closureNet, in cloneInput, priv string) {
	topo, err := net.Topology(ctx)
	if err != nil {
		return
	}
	_, _ = onGroups(ctx, topo.groups(), func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepRename, Database: in.Database, Params: clonesnap.StepParams{To: priv, Direction: clonesnap.RenameBack}})
	})
}

// recordClonedSettings is N5: the registry row of the clone, copied from the source's (the sharding, the buckets, the durability, the ledger mode, the approximate
// aggregates) with the new name, the actor and now.
func (o *Ops) recordClonedSettings(ctx context.Context, in cloneInput) error {
	// The row to copy: the live source's, or, for a clone from a snapshot, the one recorded with the snapshot (12.5).
	from, arg := `FROM kingres_cp.database_setting WHERE database_name = $1`, any(in.Source)
	if in.Snapshot != 0 {
		doc, err := o.snapshotRegistry(ctx, in.Snapshot)
		if err != nil {
			return err
		}
		from, arg = `FROM pg_catalog.jsonb_populate_record(NULL::kingres_cp.database_setting, $1::pg_catalog.jsonb)`, any(doc)
	}
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO kingres_cp.database_setting (database_name, sharding_enabled, bucket_count, durability, ledger_mode, ledger_digest_interval, approx_enabled, approx_count_distinct, approx_error_rate, created_by)
			SELECT $2, sharding_enabled, bucket_count, durability, ledger_mode, ledger_digest_interval, approx_enabled, approx_count_distinct, approx_error_rate, $3
			  `+from+`
			ON CONFLICT (database_name) DO UPDATE SET sharding_enabled = EXCLUDED.sharding_enabled, bucket_count = EXCLUDED.bucket_count, durability = EXCLUDED.durability,
			  ledger_mode = EXCLUDED.ledger_mode, ledger_digest_interval = EXCLUDED.ledger_digest_interval, approx_enabled = EXCLUDED.approx_enabled,
			  approx_count_distinct = EXCLUDED.approx_count_distinct, approx_error_rate = EXCLUDED.approx_error_rate, created_by = EXCLUDED.created_by`, arg, in.Database, in.Actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return closureErr(problem.NotFound, false, "the settings row of the source %s is not there", in.Source)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.config_value (level, scope_id, name, value, revision, updated_by) SELECT level, $2, name, value, revision, $3 FROM kingres_cp.config_value WHERE level = 'database' AND scope_id = $1 ON CONFLICT DO NOTHING`, in.Source, in.Database, in.Actor); err != nil {
			return err
		}
		return nil
	})
}

func (o *Ops) unrecordClonedSettings(ctx context.Context, in cloneInput) error {
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.database_setting WHERE database_name = $1 AND created_by = $2`, in.Database, in.Actor); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.config_value WHERE level = 'database' AND scope_id = $1 AND updated_by = $2`, in.Database, in.Actor)
		return err
	})
}

// ---------------------------------------------------------------- the opening (step 11)

// cloneStepOpen is "Open the database": the point of no return is the commit mark, written and read back before the first group opens the database; from then on the
// step only goes forward (the owner, CONNECT and the limit on every group, then the marker goes), and every error is tried again.
func (o *Ops) cloneStepOpen(ctx context.Context, env *task.Env) error {
	in, err := o.cloneInputOf(env)
	if err != nil {
		return err
	}
	priv := in.private(env.Task.ID)
	if env.Task.Mark != cloneCommitMark(priv) {
		switch res, cerr := o.commitImport(ctx, env, cloneCommitMark(priv)); res {
		case commitNot:
			net := o.closureNet()
			o.cloneBack(context.WithoutCancel(ctx), net, in, priv)
			_ = o.unrecordClonedSettings(context.WithoutCancel(ctx), in)
			if errors.Is(cerr, task.ErrCancelRequested) {
				return closureErr(problem.Conflict, false, "the clone was canceled before its commit point, so it was undone")
			}
			return closureErr(problem.Unprocessable, true, "the clone could not be committed, so it was undone: %v", cerr)
		case commitUnknown:
			return cerr
		}
	}
	return o.rollForwardLoop(ctx, env, rollForward{
		label:      "clone",
		database:   in.Database,
		once:       func(ctx context.Context) ([]string, error) { return nil, o.cloneForwardOnce(ctx, env, in, priv) },
		pausedText: "A cancel was requested; the clone is committed and was not undone. Resume the task to finish it, or cancel it to give it up without undoing anything.",
		finished:   func([]string) string { return "cloned " + in.Source + " to " + in.Database },
	})
}

// cloneForwardOnce opens the database on every group and then removes the marker on every group. Every part is idempotent (an opened database, or a finished one, counts
// as done), so it can run again after any error, a restart or another leader.
func (o *Ops) cloneForwardOnce(ctx context.Context, env *task.Env, in cloneInput, priv string) error {
	net := o.closureNet()
	topo, err := net.Topology(ctx)
	if err != nil {
		return err
	}
	groups := topo.groups()
	var src clonesnap.StepResult
	if len(groups) > 0 {
		src, err = net.Step(ctx, groups[0], clonesnap.StepRequest{Kind: clonesnap.StepInspect, Database: in.Source})
		if err != nil {
			return err
		}
	}
	lim := in.ConnLimit
	if lim == nil && src.Exists {
		l := src.ConnLimit
		if _, ok := clonesnap.ParseStamp(commentOrEmpty(src.Comment)); ok {
			l = 0
		}
		lim = &l
	}
	open := &clonesnap.Props{Open: true, Owner: in.Owner, ConnLimit: lim}
	if _, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepProps, Database: in.Database, Params: clonesnap.StepParams{Private: priv, Props: open}})
	}); err != nil {
		return err
	}
	var comment *string
	if src.Comment != nil {
		if _, ok := clonesnap.ParseStamp(*src.Comment); !ok {
			comment = src.Comment
		}
	}
	fin := &clonesnap.Props{Finish: true, Comment: comment}
	if _, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepProps, Database: in.Database, Params: clonesnap.StepParams{Private: priv, Props: fin}})
	}); err != nil {
		return err
	}
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.db_clone SET state = 'done', finished_at = now() WHERE task_id = $1 AND state = 'running'`, env.Task.ID)
		return err
	})
}

func commentOrEmpty(c *string) string {
	if c == nil {
		return ""
	}
	return *c
}

// cloneStepFinish is "Finish": the audit record.
func (o *Ops) cloneStepFinish(ctx context.Context, env *task.Env) error {
	if in, err := inputOf[cloneInput](env.Task); err == nil {
		o.auditCloneEnd(ctx, env.Task, in, true)
	}
	return env.SetDetail(ctx, "the clone is open")
}

// ---------------------------------------------------------------- the failure (OnFail)

// cloneOnFail is the OnFail hook: it reopens the source (from the record), puts back the names a rename took, drops the private copies by their marker on every group, and
// removes the registry row. A committed clone is never undone.
func (o *Ops) cloneOnFail(ctx context.Context, t task.Task) {
	in, err := inputOf[cloneInput](t)
	if err != nil || !nonceFormat(in.Nonce) {
		return
	}
	bg := context.WithoutCancel(ctx)
	o.auditCloneEnd(bg, t, in, false)
	if cloneCommitted(t) {
		if o.Log != nil {
			o.Log.Error("a clone failed after its commit point; the database is left as it is", "task", t.ID, "database", in.Database)
		}
		return
	}
	if in.Snapshot == 0 {
		o.closureOnFail(bg, t)
	}
	priv := in.private(t.ID)
	net := o.closureNet()
	o.cloneBack(bg, net, in, priv)
	if topo, err := net.Topology(bg); err == nil {
		_, _ = onGroups(bg, topo.groups(), func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
			return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepDropPrivate, Database: priv})
		})
	}
	_ = o.unrecordClonedSettings(bg, in)
	state := "failed"
	if t.Error != nil && t.Error.Code == task.CodeCanceled {
		state = "canceled"
	}
	detail := ""
	if t.Error != nil {
		detail = t.Error.Message
	}
	_ = o.asService(bg, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(bg, `UPDATE kingres_cp.db_clone SET state = $2, detail = $3, finished_at = now() WHERE task_id = $1 AND state = 'running'`, t.ID, state, detail)
		return err
	})
}

// serversButThis is the list of servers of a clone or a going back without this server: the check of the servers of an import (checkImportServers) compares with the other
// active servers, which is what the import records, and the input of a clone or of a going back names every server of the cluster, this one too. Found by the first cluster
// run of the closure test: every clone ended at its last step with "server <this server> is not an active member any more".
func (o *Ops) serversButThis(servers []string) []string {
	out := make([]string, 0, len(servers))
	for _, s := range servers {
		if s != o.ServerHost {
			out = append(out, s)
		}
	}
	return out
}
