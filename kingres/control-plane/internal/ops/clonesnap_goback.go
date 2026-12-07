// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// The task database.snapshot.revert (phase 23, design section 13): the live database is replaced, under a closure, by a snapshot of it (method swap), by a copy of the
// snapshot made while the live database is closed (copy) or while it is open (copyOpen). The live database is renamed to a private name and kept as a snapshot of kind
// beforeGoBack, which never expires. The closure steps are the engine's (closureSteps); the swap itself and everything after it are this file's.

// KindDatabaseSnapshotRevert is the task kind of a going back.
const KindDatabaseSnapshotRevert = task.KindDatabaseSnapshotRevert

// The names of the steps of database.snapshot.revert (13.3); the steps 2 to 5 are those of closureSteps.
const (
	stepGBCheck         = "Check the request"
	stepGBCopyOpen      = "Copy the snapshot while the database is open"
	stepGBCheckOpenCopy = "Check the open copy"
	stepGBCheckCopy     = "Check the copy"
	stepGBVerify        = "Verify"
	stepGBSwap          = "Swap the names"
	stepGBCarry         = "Carry the properties"
	stepGBReaders       = "End the sessions on the standbys"
	stepGBCatalog       = "Check the catalog"
	stepGBOpen          = "Open the database"
	stepGBFinish        = "Finish"
)

// goBackInput is the input of database.snapshot.revert. The embedded closure input names the live database (Database), the nonce and the reason. Snapshot is the chosen
// snapshot and Incoming its private name; Before is the id of the snapshot that keeps the state before (its private name and the name of the copy are made from it and the
// nonce); Owner is the owner of the live database, read by the request.
type goBackInput struct {
	closureInput
	Snapshot    int64         `json:"snapshot"`
	Incoming    string        `json:"incoming"`
	Before      int64         `json:"before"`
	Method      string        `json:"method"`
	Owner       string        `json:"owner"`
	Choices     []cloneChoice `json:"choices,omitempty"`
	Servers     []string      `json:"servers,omitempty"`
	Actor       string        `json:"actor"`
	Acknowledge []string      `json:"acknowledge,omitempty"`
}

// beforeName is the private name that the old live database is renamed to (the snapshot of kind beforeGoBack).
func (in goBackInput) beforeName() string { return snapshotName(in.Before, in.Nonce) }

// copyName is the private name of the copy that methods copy and copyOpen make.
func (in goBackInput) copyName() string {
	return importdb.ClonePrefix + strconv.FormatInt(in.Before, 10) + "_" + in.Nonce
}

// incoming is the database that takes the live name: the snapshot itself (swap) or the copy of it.
func (in goBackInput) incoming() string {
	if in.Method == clonesnap.GoBackSwap {
		return in.Incoming
	}
	return in.copyName()
}

func (in goBackInput) choice(server string, instance int) (cloneChoice, bool) {
	return cloneInput{Choices: in.Choices}.choice(server, instance)
}

func gbCommitMark(in goBackInput) string {
	return clonesnap.GoBackCommitStart + strconv.FormatInt(in.Before, 10)
}

func (o *Ops) snapshotRevertDefinition() task.Definition {
	steps := []task.Step{
		{Name: stepGBCheck, Run: o.gbStepCheck},
		{Name: stepGBCopyOpen, Interruptible: true, Run: o.gbStepCopyOpen},
		{Name: stepGBCheckOpenCopy, Interruptible: true, Run: o.gbStepCheckOpenCopy},
	}
	cs := o.closureSteps(o.gbCopy)
	steps = append(steps, cs[:4]...)
	steps = append(steps,
		task.Step{Name: stepGBCheckCopy, Interruptible: true, Run: o.gbStepCheckCopy},
		task.Step{Name: stepGBVerify, Interruptible: true, Run: o.gbStepVerify},
		task.Step{Name: stepGBSwap, Run: o.gbStepSwap},
		task.Step{Name: stepGBCarry, Run: o.gbStepCarry},
		task.Step{Name: stepGBReaders, Run: o.gbStepReaders},
		task.Step{Name: stepGBCatalog, Interruptible: true, Run: o.gbStepCatalog},
		task.Step{Name: stepGBOpen, Run: o.gbStepOpen},
		task.Step{Name: stepGBFinish, Run: o.gbStepFinish},
	)
	return task.Definition{
		Kind:   KindDatabaseSnapshotRevert,
		Steps:  steps,
		OnFail: func(ctx context.Context, t task.Task) { o.gbOnFail(ctx, t) },
		// The task is cancellable until the opening (13.3 step 11): the commit mark is the point of no return.
		Cancellable: func(t task.Task) bool { return !gbCommitted(t) },
		Committed:   gbCommittedNote,
	}
}

func gbCommitted(t task.Task) bool {
	in, err := inputOf[goBackInput](t)
	if err != nil {
		return false
	}
	return t.Mark == gbCommitMark(in) || t.Mark == task.MarkUnreadable
}

func gbCommittedNote(t task.Task) (string, bool) {
	if !gbCommitted(t) {
		return "", false
	}
	in, _ := inputOf[goBackInput](t)
	state := " is committed and not finished;"
	if t.Mark == task.MarkUnreadable {
		state = " may be committed (the task store could not be read) and is not finished;"
	}
	return "Going back has passed its point of no return; it only goes forward. Resume the task to finish it, or cancel it to give it up. The database " + in.Database + state +
		" nothing is undone, and going back to the snapshot before going back (snapshot " + strconv.FormatInt(in.Before, 10) + ") afterwards undoes it.", true
}

// ---------------------------------------------------------------- the input and the facts

func (o *Ops) gbInput(env *task.Env) (goBackInput, error) {
	in, err := inputOf[goBackInput](env.Task)
	if err != nil {
		return in, err
	}
	if !dbNameRE.MatchString(in.Database) || protectedDB[in.Database] || importdb.HasPrefix(in.Database) || in.Source != "" || !nonceFormat(in.Nonce) || in.Snapshot < 1 || in.Before < 1 ||
		!clonesnap.ValidGoBackMethod(in.Method) || !strings.HasPrefix(in.Incoming, importdb.SnapshotPrefix) || !dbNameRE.MatchString(in.Incoming) || in.Owner == "" {
		return in, closureErr(problem.ValidationFailed, false, "the task input names no database that can go back to a snapshot")
	}
	return in, nil
}

// gbFact keeps a fact of the going back in the settings document of the row of the snapshot that keeps the state before (a step is idempotent and may run on another
// leader: the facts must survive, like the clone's, choice 32).
func (o *Ops) gbFact(ctx context.Context, id int64, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.db_snapshot SET settings = settings || pg_catalog.jsonb_build_object($2::text, $3::jsonb) WHERE id = $1`, id, key, string(b))
		return err
	})
}

func (o *Ops) gbFacts(ctx context.Context, id int64) (map[string]json.RawMessage, error) {
	var raw []byte
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT settings FROM kingres_cp.db_snapshot WHERE id = $1`, id).Scan(&raw)
	}); err != nil {
		return nil, err
	}
	m := map[string]json.RawMessage{}
	return m, json.Unmarshal(raw, &m)
}

// ---------------------------------------------------------------- step 1: check the request

func (o *Ops) gbStepCheck(ctx context.Context, env *task.Env) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return err
	}
	if !s.DatabaseSnapshots.Enabled {
		return closureErr(problem.CloneSnapshotDisabled, false, "snapshots of databases are turned off")
	}
	row, err := o.goBackRowOf(ctx, in.Database, in.Snapshot)
	if err != nil {
		return err
	}
	// A run that was resumed finds its own row and its own closure: the checks about a closure and a count leave them out.
	var resumed bool
	_ = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.db_snapshot WHERE id = $1 AND task_id = $2)`, in.Before, env.Task.ID).Scan(&resumed)
	})
	checks, live, topo, err := o.goBackBase(ctx, in.Database, row, in.Acknowledge)
	if err != nil {
		return err
	}
	for _, c := range checks {
		if c.OK || (resumed && (c.Code == checkNotClosed || c.Code == checkSourceFree)) {
			continue
		}
		return closureErr(problem.Code(c.Code), false, "%s", c.Detail)
	}
	if in.Method != clonesnap.GoBackSwap {
		f, err := o.goBackCopyFacts(ctx, in.Database, row, s)
		if err != nil {
			return err
		}
		if resumed {
			f.Count--
		}
		if refusals := goBackMethodRefusals(in.Method, f, s); len(refusals) > 0 {
			return closureErr(problem.Code(refusals[0].Code), false, "%s", refusals[0].Detail)
		}
		if len(in.Choices) == 0 {
			return closureErr(problem.ValidationFailed, false, "the task carries no plan for the copy")
		}
	}
	// The row of the snapshot that keeps the state before, with the sizes of the old live database (read now and recorded at the end: the limits of 12.4 use them), the
	// properties that the database that takes the name gets (13.3 step 7) and the strict fingerprint of now.
	var props *clonesnap.Props
	sizes := map[string]snapSize{}
	for _, g := range topo.groups() {
		r := live[g.Group]
		sizes[strconv.Itoa(int(g.Group))] = snapSize{Instance: g.Instance, Server: g.Server, Source: r.Size, Bytes: r.Size}
		if props == nil && r.Exists {
			props = &clonesnap.Props{Carry: true, Owner: r.Owner, Grants: r.Grants, Settings: r.Settings, GrantsExact: r.AclSet}
		}
	}
	if props == nil || props.Owner == "" {
		return closureErr(problem.NotFound, false, "the database does not exist on any group")
	}
	doc := o.snapshotSettings(ctx, in.Database)
	sizesJSON, _ := json.Marshal(sizes)
	label := clonesnap.KeptStateLabel(row.Snap.Label)
	phys := in.beforeName()
	note := fmt.Sprintf("The state of the database before it went back to snapshot %d.", in.Snapshot)
	if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.db_snapshot (id, database_name, label, kind, state, physical_name, marker, taken_by, task_id, note, settings, sizes) OVERRIDING SYSTEM VALUE
			SELECT $1, $2, $3, 'beforeGoBack', 'creating', $4, $5, $6, $7, $8, $9::jsonb, $10::jsonb WHERE NOT EXISTS (SELECT 1 FROM kingres_cp.db_snapshot WHERE id = $1)`,
			in.Before, in.Database, label, phys, importdb.Marker(phys), in.Actor, env.Task.ID, note, doc, string(sizesJSON))
		return err
	}); err != nil {
		return err
	}
	if err := o.gbFact(ctx, in.Before, "props", props); err != nil {
		return err
	}
	if err := o.gbFact(ctx, in.Before, "fingerprint", topo.FP); err != nil {
		return err
	}
	return env.SetDetail(ctx, fmt.Sprintf("method %s, snapshot %d, the state before is kept as %s", in.Method, in.Snapshot, phys))
}

// ---------------------------------------------------------------- the copy (steps 4a and 1a)

// gbCopyOn makes the copy of the snapshot on one group: CREATE DATABASE <copy> TEMPLATE <snapshot>, closed from its first instant, with the marker. A copy that is cancelled is
// also cancelled on the instance by name.
func (o *Ops) gbCopyOn(ctx context.Context, in goBackInput, g closureGroup) error {
	ch, ok := in.choice(g.Server, g.Instance)
	if !ok {
		return closureErr(problem.LayoutChanged, true, "the plan has no strategy for instance %d of server %s", g.Instance, g.Server)
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return err
	}
	net := o.closureNet()
	_, err = net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepCopy, Database: in.Incoming,
		Params: clonesnap.StepParams{Private: in.copyName(), Strategy: ch.Strategy, Method: ch.Method, WaitSeconds: s.Clone.QuietSeconds, FromSnapshot: true}})
	if err != nil && ctx.Err() != nil {
		_, _ = net.Step(context.WithoutCancel(ctx), g, clonesnap.StepRequest{Kind: clonesnap.StepCancelCopy, Database: in.Incoming, Params: clonesnap.StepParams{Private: in.copyName()}})
	}
	return err
}

// gbCopy is the copy of method copy during phase C of the closure: the live database is closed and nobody uses it, the snapshot has no session by construction. The other
// methods have nothing to copy there (swap uses the snapshot itself, copyOpen made its copy before the closure).
func (o *Ops) gbCopy(ctx context.Context, env *task.Env, g closureGroup) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	if in.Method != clonesnap.GoBackCopy {
		return nil
	}
	return o.gbCopyOn(ctx, in, g)
}

// gbStepCopyOpen is step 1a of method copyOpen: the same copy, made before the closure while the live database keeps serving. Its start is kept in the facts, so a new
// leader reads it and cancels the copy when clone.maxClosedSeconds has passed; a failover or a layout task that starts during it cancels the copy within a second (8.4).
func (o *Ops) gbStepCopyOpen(ctx context.Context, env *task.Env) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	if in.Method != clonesnap.GoBackCopyOpen {
		return nil
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return err
	}
	limit := time.Duration(s.Clone.MaxClosedSeconds) * time.Second
	facts, err := o.gbFacts(ctx, in.Before)
	if err != nil {
		return err
	}
	var started time.Time
	if raw, ok := facts["copyStartedAt"]; ok {
		_ = json.Unmarshal(raw, &started)
	}
	if started.IsZero() {
		started = time.Now()
		if err := o.gbFact(ctx, in.Before, "copyStartedAt", started); err != nil {
			return err
		}
	}
	bg := context.WithoutCancel(ctx)
	if time.Since(started) > limit {
		o.gbDropCopies(bg, in)
		return closureErr(problem.ClosureDeadline, true, "the copy passed the limit of %d seconds (clone.maxClosedSeconds) and was cancelled; the database was not touched", s.Clone.MaxClosedSeconds)
	}
	net := o.closureNet()
	topo, err := net.Topology(ctx)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(closureWatchEvery)
		defer t.Stop()
		for {
			select {
			case <-wctx.Done():
				return
			case <-stop:
				return
			case <-t.C:
			}
			if time.Since(started) > limit {
				cancel(closureErr(problem.ClosureDeadline, true, "the copy passed the limit of the closed time (clone.maxClosedSeconds) and was cancelled; the database was not touched"))
				return
			}
			if b, err := o.closureBlockers(wctx, env.Task.ID, true); err == nil && len(b) > 0 {
				cancel(closureErr(problem.LayoutChanged, true, "%s; the copy was cancelled and the database was not touched", strings.Join(b, "; ")))
				return
			}
		}
	}()
	_, cerr := onGroups(wctx, topo.groups(), func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return clonesnap.StepResult{}, o.gbCopyOn(ctx, in, g)
	})
	close(stop)
	<-done
	if cause := context.Cause(wctx); cause != nil && !errors.Is(cause, context.Canceled) {
		o.gbDropCopies(bg, in)
		return cause
	}
	if cerr != nil {
		if ctx.Err() != nil {
			o.gbDropCopies(bg, in)
		}
		return cerr
	}
	return env.SetDetail(ctx, fmt.Sprintf("the copy %s was made on %d groups in %s", in.copyName(), len(topo.groups()), time.Since(started).Round(time.Millisecond)))
}

// gbCheckCopy is the check of the copy (N1 and N2 of 12.5): it exists on every group with its marker, is closed, and has the size of the snapshot within the tolerance.
func (o *Ops) gbCheckCopy(ctx context.Context, in goBackInput, groups []closureGroup) error {
	row, err := o.goBackRowOf(ctx, in.Database, in.Snapshot)
	if err != nil {
		return err
	}
	net := o.closureNet()
	copyName := in.copyName()
	res, err := o.gbInspect(ctx, net, groups, copyName, true)
	if err != nil {
		return err
	}
	for _, g := range groups {
		r := res[g.Group]
		switch {
		case !r.Exists:
			return closureErr(problem.Unprocessable, false, "the copy does not exist on group %d (server %s)", g.Group, g.Server)
		case r.Comment == nil || *r.Comment != importdb.Marker(copyName) || !r.Marked:
			return closureErr(problem.Unprocessable, false, "the copy on group %d does not carry the marker of this task", g.Group)
		case r.AllowConn || r.ConnLimit != 0:
			return closureErr(problem.Unprocessable, false, "the copy on group %d accepts clients", g.Group)
		}
		sz, ok := row.Sizes[g.Group]
		if !ok {
			return closureErr(problem.Unprocessable, false, "the snapshot has no recorded size for group %d", g.Group)
		}
		if !sizesAgree(sz.Bytes, r.Size) {
			return closureErr(problem.Unprocessable, false, "the copy on group %d is %d bytes and the snapshot was %d: a copy that differs by more than 1 percent is not trusted", g.Group, r.Size, sz.Bytes)
		}
	}
	return nil
}

// gbStepCheckOpenCopy is step 1b: the copy that was made while the database was open is checked, and the topology is read again before the closure (it may have changed
// during the copy, 13.2): a difference ends the task before the closure and removes the copies.
func (o *Ops) gbStepCheckOpenCopy(ctx context.Context, env *task.Env) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	if in.Method != clonesnap.GoBackCopyOpen {
		return nil
	}
	net := o.closureNet()
	topo, err := net.Topology(ctx)
	if err != nil {
		return err
	}
	facts, err := o.gbFacts(ctx, in.Before)
	if err != nil {
		return err
	}
	var before clonesnap.Fingerprint
	if raw, ok := facts["fingerprint"]; ok {
		_ = json.Unmarshal(raw, &before)
	}
	if d := before.Diff(topo.FP, true); len(d) > 0 {
		o.gbDropCopies(context.WithoutCancel(ctx), in)
		return closureErr(problem.LayoutChanged, true, "the topology changed during the copy: %s", strings.Join(d, "; "))
	}
	row, err := o.goBackRowOf(ctx, in.Database, in.Snapshot)
	if err != nil {
		return err
	}
	if d := row.FP.Stored().Diff(topo.FP.Stored(), false); len(d) > 0 {
		o.gbDropCopies(context.WithoutCancel(ctx), in)
		return closureErr(problem.TopologyChanged, false, "%s", strings.Join(d, "; "))
	}
	if err := o.gbCheckCopy(ctx, in, topo.groups()); err != nil {
		return err
	}
	return env.SetDetail(ctx, fmt.Sprintf("%d copies checked", len(topo.groups())))
}

// gbStepCheckCopy is step 4b of method copy: the copy that was made under the closure is checked.
func (o *Ops) gbStepCheckCopy(ctx context.Context, env *task.Env) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	if in.Method != clonesnap.GoBackCopy {
		return nil
	}
	e, _, groups, err := o.gbEngine(ctx, env)
	if err != nil {
		return err
	}
	_ = e
	if err := o.gbCheckCopy(ctx, in, groups); err != nil {
		return err
	}
	return env.SetDetail(ctx, fmt.Sprintf("%d copies checked", len(groups)))
}

// gbEngine is the engine of the closure, its record and the primary of every group of the record, after the strict fingerprint was compared with the topology now.
func (o *Ops) gbEngine(ctx context.Context, env *task.Env) (*closureEngine, *closureRecord, []closureGroup, error) {
	e, err := o.newClosureEngine(env.Task)
	if err != nil {
		return nil, nil, nil, err
	}
	rec, err := e.recordOf(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := e.checkTopology(ctx, rec); err != nil {
		return nil, nil, nil, err
	}
	return e, rec, groupsOf(rec.FP), nil
}

// ---------------------------------------------------------------- step 5: verify

func (o *Ops) gbStepVerify(ctx context.Context, env *task.Env) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	_, rec, groups, err := o.gbEngine(ctx, env)
	if err != nil {
		return err
	}
	net := o.closureNet()
	incoming := in.incoming()
	res, err := o.gbInspect(ctx, net, groups, incoming, false)
	if err != nil {
		return err
	}
	live, err := o.gbInspect(ctx, net, groups, in.Database, false)
	if err != nil {
		return err
	}
	for _, g := range groups {
		r, l := res[g.Group], live[g.Group]
		gr, _ := rec.group(g.Group)
		stamp := clonesnap.Stamp{Task: env.Task.ID, Nonce: in.Nonce, OrigLimit: gr.OrigLimit}
		switch {
		case !r.Exists || r.Comment == nil || *r.Comment != importdb.Marker(incoming):
			return closureErr(problem.Unprocessable, false, "the incoming database %s does not exist with its marker on group %d (server %s)", incoming, g.Group, g.Server)
		case r.Sessions+r.ServiceSessions > 0:
			return closureErr(problem.Unprocessable, true, "the incoming database %s has a session on group %d", incoming, g.Group)
		case !l.Exists || l.Stamp == nil || *l.Stamp != stamp:
			return closureErr(problem.DatabaseClosed, false, "the live database is not closed by this task on group %d", g.Group)
		}
		if b, err := o.gbInspect(ctx, net, []closureGroup{g}, in.beforeName(), false); err != nil {
			return err
		} else if b[g.Group].Exists {
			return closureErr(problem.AlreadyExists, false, "a database named %s exists on group %d", in.beforeName(), g.Group)
		}
	}
	return env.SetDetail(ctx, fmt.Sprintf("%d groups verified", len(groups)))
}

// ---------------------------------------------------------------- step 6: swap the names

// gbSwapParams are the parameters of StepSwap for the group.
func gbSwapParams(e *closureEngine, rec *closureRecord, in goBackInput, g closureGroup, dir string) clonesnap.StepParams {
	gr, _ := rec.group(g.Group)
	p := e.params(gr)
	p.Incoming, p.Before, p.Direction = in.incoming(), in.beforeName(), dir
	p.Props = &clonesnap.Props{Owner: in.Owner}
	return p
}

// gbSwapBack reverts the swap on every group of the record, by the markers (the same transaction, backwards). A group that was not swapped is left as it is.
func (o *Ops) gbSwapBack(ctx context.Context, e *closureEngine, rec *closureRecord, in goBackInput) error {
	net := o.closureNet()
	topo, err := net.Topology(ctx)
	if err != nil {
		return err
	}
	primary := map[int32]closureGroup{}
	for _, g := range topo.groups() {
		primary[g.Group] = g
	}
	var groups []closureGroup
	for _, gr := range rec.Groups {
		if g, ok := primary[gr.Group]; ok {
			groups = append(groups, g)
		}
	}
	_, err = onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepSwap, Database: in.Database, Params: gbSwapParams(e, rec, in, g, clonesnap.SwapBack)})
	})
	return err
}

// gbRevertNote reverts the swap and says so; a task that may be committed is left alone (the mark is read first).
func (o *Ops) gbRevertNote(ctx context.Context, env *task.Env, e *closureEngine, rec *closureRecord, in goBackInput) string {
	bg := context.WithoutCancel(ctx)
	if got, rerr := env.ReadMark(bg); rerr != nil || got == gbCommitMark(in) {
		return importMaybeCommittedNote
	}
	if err := o.gbSwapBack(bg, e, rec, in); err != nil {
		return "; the swap could not be reverted on every group (" + firstSentence(err) + "): the failure path repeats it"
	}
	return "; the swap was reverted"
}

func (o *Ops) gbStepSwap(ctx context.Context, env *task.Env) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	if env.Task.Mark == gbCommitMark(in) {
		return nil
	}
	e, rec, groups, err := o.gbEngine(ctx, env)
	if err != nil {
		return err
	}
	net := o.closureNet()
	if _, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepSwap, Database: in.Database, Params: gbSwapParams(e, rec, in, g, clonesnap.SwapForward)})
	}); err != nil {
		return fmt.Errorf("%w%s", err, o.gbRevertNote(ctx, env, e, rec, in))
	}
	return env.SetDetail(ctx, fmt.Sprintf("the names were swapped on %d groups", len(groups)))
}

// ---------------------------------------------------------------- step 7: carry the properties

func (o *Ops) gbStepCarry(ctx context.Context, env *task.Env) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	if env.Task.Mark == gbCommitMark(in) {
		return nil
	}
	facts, err := o.gbFacts(ctx, in.Before)
	if err != nil {
		return err
	}
	var props clonesnap.Props
	if raw, ok := facts["props"]; !ok || json.Unmarshal(raw, &props) != nil || !props.Carry {
		return closureErr(problem.InternalError, false, "the properties of the old live database were not recorded")
	}
	e, rec, groups, err := o.gbEngine(ctx, env)
	if err != nil {
		return err
	}
	net := o.closureNet()
	if _, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		gr, _ := rec.group(g.Group)
		p := e.params(gr)
		p.Props = &props
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepProps, Database: in.Database, Params: p})
	}); err != nil {
		return fmt.Errorf("%w%s", err, o.gbRevertNote(ctx, env, e, rec, in))
	}
	return env.SetDetail(ctx, "the owner, the grants and the settings were carried")
}

// ---------------------------------------------------------------- step 8: end the sessions on the standbys

func (o *Ops) gbStepReaders(ctx context.Context, env *task.Env) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	if env.Task.Mark == gbCommitMark(in) {
		return nil
	}
	e, rec, groups, err := o.gbEngine(ctx, env)
	if err != nil {
		return err
	}
	net := o.closureNet()
	// The old live database has the private name now; its oid is the one a standby's sessions are bound to.
	old, err := o.gbInspect(ctx, net, groups, in.beforeName(), false)
	if err != nil {
		return fmt.Errorf("%w%s", err, o.gbRevertNote(ctx, env, e, rec, in))
	}
	ended := 0
	for _, g := range groups {
		oid := old[g.Group].Oid
		if oid == 0 {
			return fmt.Errorf("%w%s", closureErr(problem.Unprocessable, false, "the old live database %s was not found on group %d", in.beforeName(), g.Group), o.gbRevertNote(ctx, env, e, rec, in))
		}
		for _, srv := range rec.FP.Servers {
			r, err := net.Step(ctx, closureGroup{Group: g.Group, Server: srv, Instance: 0}, clonesnap.StepRequest{Kind: clonesnap.StepEndReaders, Database: in.beforeName(),
				Params: clonesnap.StepParams{ReaderOid: oid, ReaderGroup: g.Group}})
			if err != nil {
				return fmt.Errorf("%w%s", stepError(closureGroup{Group: g.Group, Server: srv}, err), o.gbRevertNote(ctx, env, e, rec, in))
			}
			ended += r.SessionsEnded
		}
	}
	return env.SetDetail(ctx, fmt.Sprintf("%d sessions on standbys ended", ended))
}

// ---------------------------------------------------------------- step 9: check the catalog

// gbCheckCluster runs kingres.check_cluster() in the database at the live name and fails on a finding.
func (o *Ops) gbCheckCluster(ctx context.Context, db string) error {
	if o.Service == nil {
		return errors.New("this server has no managed instance")
	}
	c, err := o.Service.ServiceConn(ctx, db)
	if err != nil {
		return closureErr(problem.ServerUnreachable, true, "the service role cannot connect to the database now")
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	shard, err := extPresent(ctx, c, extguard.Shard)
	if err != nil || !shard.Present {
		return err
	}
	var rows int
	if err := c.QueryRow(ctx, `SELECT count(*)::pg_catalog.int4 FROM kingres.check_cluster()`).Scan(&rows); err != nil {
		return closureErr(problem.Unprocessable, true, "check_cluster could not be run: %v", firstSentence(err))
	}
	if rows > 0 {
		return closureErr(problem.Unprocessable, false, "check_cluster reports %d findings", rows)
	}
	return nil
}

// gbStepCatalog is the catalog check of the import (R27): the kingres.node rows of the database at the live name against the system database's copy, no failover or
// switchover unfinished, check_cluster clean. On a difference the swap is reverted on every group and the task fails (rule 16).
func (o *Ops) gbStepCatalog(ctx context.Context, env *task.Env) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	if env.Task.Mark == gbCommitMark(in) {
		return nil
	}
	e, rec, _, err := o.gbEngine(ctx, env)
	if err != nil {
		return err
	}
	if err := o.checkImportCatalog(ctx, in.Database); err != nil {
		return fmt.Errorf("%w%s", err, o.gbRevertNote(ctx, env, e, rec, in))
	}
	if err := o.gbCheckCluster(ctx, in.Database); err != nil {
		return fmt.Errorf("%w%s", err, o.gbRevertNote(ctx, env, e, rec, in))
	}
	return env.SetDetail(ctx, "the catalog agrees with the system database")
}

// ---------------------------------------------------------------- step 11: open the database

// gbStepOpen is the point of no return: the catalog is checked once more immediately before the commit mark (a failover that raced the steps 6 to 9 reverts the swap instead of
// opening a database that names a demoted primary), the mark is written and read back, and from then on the step only goes forward.
func (o *Ops) gbStepOpen(ctx context.Context, env *task.Env) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	mark := gbCommitMark(in)
	if env.Task.Mark != mark {
		e, rec, _, err := o.gbEngine(ctx, env)
		if err != nil {
			return err
		}
		revert := func() string { return o.gbRevertNote(ctx, env, e, rec, in) }
		if err := o.recheckImportCatalog(ctx, in.Database, o.serversButThis(in.Servers), revert); err != nil {
			return err
		}
		switch res, cerr := o.commitImport(ctx, env, mark); res {
		case commitNot:
			note := revert()
			if errors.Is(cerr, task.ErrCancelRequested) {
				return closureErr(problem.Conflict, false, "going back was canceled before its commit point, so it was undone%s", note)
			}
			return closureErr(problem.Unprocessable, true, "going back could not be committed, so it was undone%s: %v", note, cerr)
		case commitUnknown:
			return cerr
		}
	}
	return o.rollForwardLoop(ctx, env, rollForward{
		label:      "going back",
		database:   in.Database,
		once:       func(ctx context.Context) ([]string, error) { return nil, o.gbForwardOnce(ctx, env, in) },
		pausedText: "A cancel was requested; going back is committed and was not undone. Resume the task to finish it, or cancel it to give it up without undoing anything.",
		finished:   func([]string) string { return "went back to snapshot " + strconv.FormatInt(in.Snapshot, 10) },
	})
}

// gbForwardOnce is what goes forward after the mark, every part idempotent: the rows (the chosen snapshot is consumed by swap, the kept state becomes ready with the
// fingerprint of the closure, its sizes and no expiry, C-j), then the opening of the database on every group from the closure record.
func (o *Ops) gbForwardOnce(ctx context.Context, env *task.Env, in goBackInput) error {
	e, err := o.newClosureEngine(env.Task)
	if err != nil {
		return err
	}
	rec, err := o.readClosure(ctx, in.Database)
	if err != nil {
		return err
	}
	if rec != nil && rec.Task == env.Task.ID {
		// The table snapshots of the database are those of the database that took the name: the registry is rebuilt from what it holds (13.3 step 10, 14.2).
		if _, _, _, err := o.ReconcileTableSnapshots(ctx, in.Database); err != nil {
			return err
		}
		fp, _ := json.Marshal(rec.FP.Stored())
		ms := int(time.Since(rec.ClosedAt) / time.Millisecond)
		if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
			if in.Method == clonesnap.GoBackSwap {
				if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.db_snapshot WHERE id = $1`, in.Snapshot); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, `UPDATE kingres_cp.db_snapshot SET state = 'ready', taken_at = now(), topology = $2::jsonb, closed_ms = $3 WHERE id = $1 AND state = 'creating'`, in.Before, string(fp), ms)
			return err
		}); err != nil {
			return err
		}
	}
	return e.Reopen(ctx)
}

func (o *Ops) gbStepFinish(ctx context.Context, env *task.Env) error {
	in, err := o.gbInput(env)
	if err != nil {
		return err
	}
	o.auditGoBackEnd(ctx, env.Task, in, true)
	return env.SetDetail(ctx, fmt.Sprintf("the database went back to snapshot %d; the state before is kept as snapshot %d, which does not expire by itself", in.Snapshot, in.Before))
}

// ---------------------------------------------------------------- the failure (OnFail)

// gbDropCopies cancels a copy that may still run and drops the copies by their marker on every group; a group that cannot be reached keeps its copy (the marker finds it).
func (o *Ops) gbDropCopies(ctx context.Context, in goBackInput) {
	if in.Method == clonesnap.GoBackSwap {
		return
	}
	net := o.closureNet()
	topo, err := net.Topology(ctx)
	if err != nil {
		return
	}
	_, _ = onGroups(ctx, topo.groups(), func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		_, _ = net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepCancelCopy, Database: in.Incoming, Params: clonesnap.StepParams{Private: in.copyName()}})
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepDropPrivate, Database: in.copyName()})
	})
}

// gbOnFail is the OnFail hook: before the commit mark it reverts a swap that was made, reopens the live database from its record, removes the copies and the row that was
// to keep the state before; after the mark nothing is undone.
func (o *Ops) gbOnFail(ctx context.Context, t task.Task) {
	in, err := inputOf[goBackInput](t)
	if err != nil || !nonceFormat(in.Nonce) || in.Before < 1 || !clonesnap.ValidGoBackMethod(in.Method) {
		return
	}
	bg := context.WithoutCancel(ctx)
	o.auditGoBackEnd(bg, t, in, false)
	if gbCommitted(t) {
		if o.Log != nil {
			o.Log.Error("going back to a snapshot failed after its commit point; the database is left as it is", "task", t.ID, "database", in.Database)
		}
		return
	}
	if e, err := o.newClosureEngine(t); err == nil {
		if rec, err := o.readClosure(bg, in.Database); err == nil && rec != nil && rec.Task == t.ID {
			if err := o.gbSwapBack(bg, e, rec, in); err != nil && o.Log != nil {
				o.Log.Error("the swap of a going back could not be reverted", "task", t.ID, "database", in.Database, "error", err)
			}
		}
	}
	o.closureOnFail(bg, t)
	o.gbDropCopies(bg, in)
	_ = o.asService(bg, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(bg, `DELETE FROM kingres_cp.db_snapshot WHERE id = $1 AND state = 'creating' AND task_id = $2`, in.Before, t.ID)
		return err
	})
}
