// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdcruntime is the task side of the permanent mirror (design phase 25, section 18): the definitions of the twelve task kinds, the driver that does the steps that
// need no runner (the repair of the guard, the release of an orphan guard), and the Runtime that the REST handlers call to start a task. The steps that need the runner or a
// source (the preflight, the preparation, the snapshot, the stop, the cutover and the finish) answer that the runner is not available until the runner is built (part 3).
package cdcruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdckeeper"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcrun"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsettings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsource"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The task kinds (the contract's TaskKind members of phase 25).
const (
	KindPreflight      = "cdc.preflight"
	KindPrepare        = "cdc.prepare"
	KindSnapshotTable  = "cdc.snapshot.table"
	KindStop           = "cdc.stop"
	KindGuardRepair    = "cdc.guard.repair"
	KindResumeRestore  = "cdc.resumeAfterRestore"
	KindRelease        = "cdc.release"
	KindAbandon        = "cdc.abandon"
	KindCutoverPlan    = "cdc.cutover.plan"
	KindCutover        = "cdc.cutover"
	KindCutoverCancel  = "cdc.cutover.cancel"
	KindFinish         = "cdc.finish"
	subjectType        = "cdc"
	releaseSubjectBase = "release:"
)

// Kinds lists the kinds in the order of the design.
var Kinds = []string{KindPreflight, KindPrepare, KindSnapshotTable, KindStop, KindGuardRepair, KindResumeRestore, KindRelease, KindAbandon, KindCutoverPlan, KindCutover,
	KindCutoverCancel, KindFinish}

// TaskInput is the input of a task of the feature: the mirror and the database (so that phases 22 and 23 and the matrix can read them), no secret.
type TaskInput struct {
	MirrorID int64  `json:"mirrorId,omitempty"`
	Database string `json:"database,omitempty"`
	// Tables are "schema.name", for the release of an orphan guard and the table tasks.
	Tables []string `json:"tables,omitempty"`
	// Owner is the role that gets the tables of a release.
	Owner string `json:"owner,omitempty"`
	// Request is the rest of the request of the administrator (the acknowledgements and the like).
	Request map[string]any `json:"request,omitempty"`
}

// Nodes is the cluster side: the nodes of the guard, and the owner of a table (to find the mirror of an orphan guard).
type Nodes interface {
	cdckeeper.Nodes
	// TableOwner returns the owner role of a table, read through the router; "" when the table does not exist.
	TableOwner(ctx context.Context, database, schema, table string) (string, error)
}

// Records is what the driver reads of the records.
type Records interface {
	GetMirror(ctx context.Context, id int64) (cdcstore.Mirror, error)
	ListTables(ctx context.Context, id int64) ([]cdcstore.TableRecord, error)
	AppendEvent(ctx context.Context, id int64, code, table string, detail any) error
	ObjectsLeft(ctx context.Context, id int64) (int, error)
	DeleteMirror(ctx context.Context, id int64) error
}

// Driver does the steps.
type Driver struct {
	// startCheck replaces the check of the start (tests only).
	startCheck  func(ctx context.Context, m cdcstore.Mirror, in TaskInput) error
	Records     Records
	Nodes       Nodes
	ServiceRole string
	// Run and Sources are the native mirror's side (cdc.prepare, cdc.snapshot.table, cdc.stop); nil: those kinds answer runner_unavailable.
	Run RunRecords
	// Cut, Target, Settings, Stream and CutSource are the cutover's side: its records, a session on the target database as the service role (through the router), the
	// cluster settings, the live view of the stream of a mirror on this server, and the source of a cutover (nil: the native PostgreSQL source over Sources).
	Cut       CutRecords
	Target    func(ctx context.Context, database string) (*pgx.Conn, error)
	Settings  func(ctx context.Context) (cdcsettings.Settings, error)
	Stream    func(mirrorID int64) *cdcrun.Activity
	CutSource func(ctx context.Context, m cdcstore.Mirror, s cdcstore.Source) (CutoverSource, error)
	Sources   Sources
	// Observer is the observer session of the runner of the Debezium kinds (nil: those kinds answer runner_unavailable).
	Observer Observer
	// Dbz is the opener of the runs of the Debezium kinds; the cutover asks it for the live session of a mirror (the proof of the level).
	Dbz *cdcrun.Debezium
	// Audit records an event of the system (never a secret or a value); nil records none.
	Audit func(ctx context.Context, action string, details map[string]any)
}

type stepSpec struct {
	name string
	run  func(d *Driver, ctx context.Context, in TaskInput) error
}

func unavailable(string) stepSpec {
	return stepSpec{name: "run", run: func(*Driver, context.Context, TaskInput) error {
		return problem.New(problem.RunnerUnavailable, "The runner of mirrors is not built into this server yet; this step cannot run.")
	}}
}

var steps = map[string][]stepSpec{
	KindGuardRepair:   {{"compare", (*Driver).compare}, {"remake", (*Driver).remake}, {"record", (*Driver).recordRepair}},
	KindAbandon:       {{"remove", (*Driver).abandon}},
	KindRelease:       {{"find", (*Driver).findOrphans}, {"release", (*Driver).release}},
	KindPreflight:     {{"begin", (*Driver).preflightBegin}, {"run", (*Driver).preflightRun}},
	KindPrepare:       {{"begin", (*Driver).prepareBegin}, {"source", (*Driver).prepareSource}, {"tables", (*Driver).prepareTables}, {"guard", (*Driver).prepareGuard}},
	KindSnapshotTable: {{"begin", (*Driver).snapshotBegin}, {"tables", (*Driver).snapshotTables}},
	KindStop:          {{"begin", (*Driver).stopBegin}, {"source", (*Driver).stopSource}, {"tables", (*Driver).stopTables}, {"finish", (*Driver).stopFinish}},
	KindCutoverPlan:   {{"plan", (*Driver).cutoverPlan}},
	KindCutover: {{"begin", (*Driver).cutoverBegin}, {"level", (*Driver).cutoverLevel}, {"verify", (*Driver).cutoverVerify}, {"sequences", (*Driver).cutoverSequences},
		{"foreignKeys", (*Driver).cutoverForeignKeys}},
	KindCutoverCancel: {{"cancel", (*Driver).cutoverCancel}},
	KindFinish:        {{"prove", (*Driver).finishProve}, {"commit", (*Driver).finishCommit}, {"source", (*Driver).finishSource}, {"tables", (*Driver).finishTables}, {"end", (*Driver).finishEnd}},
}

// Definitions returns the task definitions of the twelve kinds over the driver (nil: every step answers that it is not built).
func Definitions(d *Driver) []task.Definition {
	var defs []task.Definition
	for _, kind := range Kinds {
		kind := kind
		specs, ok := steps[kind]
		if !ok || d == nil {
			specs = []stepSpec{unavailable(kind)}
		}
		var st []task.Step
		for _, sp := range specs {
			sp := sp
			st = append(st, task.Step{Name: sp.name, Run: func(ctx context.Context, env *task.Env) error {
				var in TaskInput
				if len(env.Task.Input) > 0 {
					if err := json.Unmarshal(env.Task.Input, &in); err != nil {
						return fmt.Errorf("reading the task input: %w", err)
					}
				}
				return sp.run(d, ctx, in)
			}})
		}
		defs = append(defs, task.Definition{Kind: kind, Steps: st})
	}
	return defs
}

func (d *Driver) mirror(ctx context.Context, in TaskInput) (cdcstore.Mirror, []cdckeeper.GuardTable, error) {
	m, err := d.Records.GetMirror(ctx, in.MirrorID)
	if err != nil {
		return m, nil, err
	}
	recs, err := d.Records.ListTables(ctx, in.MirrorID)
	return m, cdckeeper.TablesOf(recs), err
}

// compare reads the guard on every server and fails when the mirror is not in a state that has one.
func (d *Driver) compare(ctx context.Context, in TaskInput) error {
	m, tables, err := d.mirror(ctx, in)
	if err != nil {
		return err
	}
	if !cdccutover.State(m.State).Active() || m.State == "preparing" {
		return problem.New(problem.Conflict, "The mirror has no guard in the state "+m.State+".")
	}
	servers, err := d.Nodes.Servers(ctx, m.Database)
	if err != nil {
		return err
	}
	for _, s := range servers {
		if _, err := d.Nodes.Observe(ctx, m.Database, s, m.ID, plainTables(tables)); err != nil {
			return fmt.Errorf("reading the guard on %s: %w", s, err)
		}
	}
	return nil
}

func plainTables(ts []cdckeeper.GuardTable) []cdcguard.Table {
	out := make([]cdcguard.Table, len(ts))
	for i, t := range ts {
		out[i] = t.Table
	}
	return out
}

func (d *Driver) remake(ctx context.Context, in TaskInput) error {
	m, tables, err := d.mirror(ctx, in)
	if err != nil {
		return err
	}
	return cdckeeper.Repair(ctx, d.Nodes, m, d.ServiceRole, tables)
}

func (d *Driver) recordRepair(ctx context.Context, in TaskInput) error {
	if err := d.Records.AppendEvent(ctx, in.MirrorID, "guard_repaired", "", nil); err != nil {
		return err
	}
	if d.Audit != nil {
		d.Audit(ctx, "repairCdcMirrorGuard", map[string]any{"mirrorId": in.MirrorID})
	}
	return nil
}

// abandon removes the record of a mirror that is draft, ready, stopped, finished or failed (the state is checked by the store: an active mirror answers mirror_active). A mirror
// that still has recorded objects is refused: they are released first, so that nothing is left behind without a record.
func (d *Driver) abandon(ctx context.Context, in TaskInput) error {
	if err := d.clearSourceLeftovers(ctx, in.MirrorID); err != nil {
		return err
	}
	if err := d.clearTargetTables(ctx, in.MirrorID); err != nil {
		return err
	}
	if err := d.clearTargetProgress(ctx, in.MirrorID); err != nil {
		return err
	}
	n, err := d.Records.ObjectsLeft(ctx, in.MirrorID)
	if err != nil {
		return err
	}
	if n > 0 {
		return problem.New(problem.Conflict, fmt.Sprintf("The mirror still has %d recorded objects; release its tables first.", n))
	}
	if err := d.Records.DeleteMirror(ctx, in.MirrorID); err != nil {
		return cdcsource.Problem(err)
	}
	if d.Audit != nil {
		d.Audit(ctx, "deleteCdcMirror", map[string]any{"mirrorId": in.MirrorID})
	}
	return nil
}

// orphanID reads the mirror id from the owner role of a table (kingres_mirror_<id>).
func orphanID(owner string) (int64, bool) {
	rest, ok := strings.CutPrefix(owner, "kingres_mirror_")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	return id, err == nil && id > 0
}

func splitTable(s string) (schema, name string, err error) {
	i := strings.LastIndex(s, ".")
	if i <= 0 || i == len(s)-1 {
		return "", "", fmt.Errorf("%q is not a table name of the form schema.table", s)
	}
	return s[:i], s[i+1:], nil
}

// findOrphans checks that every table is owned by the owner role of a mirror and that no active mirror of the database has it.
func (d *Driver) findOrphans(ctx context.Context, in TaskInput) error {
	if len(in.Tables) == 0 {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/tables", Message: "name at least one table", Code: "required"})
	}
	for _, t := range in.Tables {
		schema, name, err := splitTable(t)
		if err != nil {
			return err
		}
		owner, err := d.Nodes.TableOwner(ctx, in.Database, schema, name)
		if err != nil {
			return err
		}
		id, ok := orphanID(owner)
		if !ok {
			return problem.New(problem.Conflict, "The table "+t+" is not guarded by a mirror.")
		}
		if m, err := d.Records.GetMirror(ctx, id); err == nil && cdccutover.State(m.State).Active() {
			return problem.New(problem.MirrorActive, "The table "+t+" belongs to the active mirror "+m.Name+"; stop it first.")
		} else if err != nil {
			var ce *cdcstore.Error
			if !errors.As(err, &ce) || ce.Code != cdcstore.CodeNotFound {
				return err
			}
		}
	}
	return nil
}

// release removes the guard of the tables of an orphan mirror and gives them to the owner; it drops the roles of a mirror when no table of it is left guarded.
func (d *Driver) release(ctx context.Context, in TaskInput) error {
	if in.Owner == "" {
		return problem.New(problem.OwnerRoleInvalid, "The requesting role is not known.")
	}
	servers, err := d.Nodes.Servers(ctx, in.Database)
	if err != nil {
		return err
	}
	for _, t := range in.Tables {
		schema, name, err := splitTable(t)
		if err != nil {
			return err
		}
		owner, err := d.Nodes.TableOwner(ctx, in.Database, schema, name)
		if err != nil {
			return err
		}
		id, ok := orphanID(owner)
		if !ok {
			continue // released already
		}
		spec := cdcguard.Spec{MirrorID: id, ServiceRole: d.ServiceRole}
		if err := d.releaseTable(ctx, spec, in.Database, servers, schema, name, cdcguard.KindDistributed, in.Owner); err != nil {
			return err
		}
		if d.Audit != nil {
			d.Audit(ctx, "releaseCdcMirrorTables", map[string]any{"database": in.Database, "table": t, "mirrorId": id})
		}
	}
	return nil
}

// StartTask starts a task through the engine: ops.(*Ops).StartTask.
type StartTask func(ctx context.Context, kind, subjType, subjID string, input any, actor string) (task.Task, error)

// Runtime implements the CdcRuntime of the REST handlers.
type Runtime struct {
	Records Records
	StartFn StartTask
	// Servers and TestSource are the parts that need the runner; nil answers runner_unavailable.
	ServersFn    func(ctx context.Context) ([]api.CdcServer, error)
	TestSourceFn func(ctx context.Context, src cdcstore.Source) (api.CdcSourceTest, error)
	// PGTestFn tests a source of kind postgres natively (the reader of phase 24 needs no runner); nil: the kind answers like the others.
	PGTestFn func(ctx context.Context, src cdcstore.Source) (api.CdcSourceTest, error)
	// Capability lists the servers that lack the package of change data capture (Debezium kinds only); nil: no gate.
	Capability func(ctx context.Context) ([]string, error)
	// CheckStartFn is the check of the start made in the request (Driver.CheckStart).
	CheckStartFn func(ctx context.Context, mirrorID int64, req map[string]any) error
	// KeyRefusalsFn is the check of the keys made where a mirror is created or its tables are changed (Driver.KeyRefusals); nil: no check there.
	KeyRefusalsFn func(ctx context.Context, sourceID int64, insertOnly map[string]bool) []cdcnative.TableRefusal
	// Container says that the cluster was formed by the Kubernetes chart or operator (orchestrator: kubernetes); Sidecar says that this server has the runner sidecar (the chart value
	// cdc.enabled; KINGRES_CDC_SOCKET is set). Without it a source of a Debezium kind is refused there (RequireHost); a PostgreSQL source is not.
	Container, Sidecar bool
	// FreeMemory gives the free memory of this server's runner, the memory one more runner needs, and whether the first is known (nil: no check).
	FreeMemory func(ctx context.Context) (free, need int64, known bool)
}

var supported = map[string]bool{KindGuardRepair: true, KindPreflight: true, KindRelease: true, KindAbandon: true, KindPrepare: true, KindSnapshotTable: true, KindStop: true, KindCutoverPlan: true, KindCutover: true, KindCutoverCancel: true, KindFinish: true}

// Start creates the task of a kind for a mirror. A kind that needs the runner answers 503 runner_unavailable and creates nothing.
func (r *Runtime) Start(ctx context.Context, kind string, mirrorID int64, by cdcstore.Actor, input map[string]any) (task.Task, error) {
	if !supported[kind] || r.StartFn == nil {
		return task.Task{}, problem.New(problem.RunnerUnavailable, "The runner of mirrors is not built into this server yet.").WithRetryAfter(30)
	}
	in := TaskInput{MirrorID: mirrorID, Request: input}
	subj := strconv.FormatInt(mirrorID, 10)
	switch kind {
	case KindRelease:
		db, _ := input["databaseName"].(string)
		if db == "" {
			return task.Task{}, problem.Validation("The request is not valid.", problem.FieldError{Field: "/databaseName", Message: "is required", Code: "required"})
		}
		in.Database, in.Owner, in.Request = db, by.Name, nil
		if ts, ok := input["tables"].([]string); ok {
			in.Tables = ts
		}
		subj = releaseSubjectBase + db
	default:
		m, err := r.Records.GetMirror(ctx, mirrorID)
		if err != nil {
			return task.Task{}, err
		}
		in.Database = m.Database
		if kind == KindStop || kind == KindCutoverPlan {
			in.Owner = by.Name // the owner of the tables that are kept; the requester of a plan
		}
		if kind == KindFinish {
			in.Owner, _ = input["owner"].(string)
			if in.Owner == "" {
				in.Owner = by.Name
			}
		}
	}
	t, err := r.StartFn(ctx, kind, subjectType, subj, in, by.Name)
	if errors.Is(err, task.ErrSubjectBusy) {
		return t, problem.New(problem.OperationInProgress, "Another task of this mirror is unfinished.")
	}
	return t, err
}

// Servers implements the handler's interface.
func (r *Runtime) Servers(ctx context.Context) ([]api.CdcServer, error) {
	if r.ServersFn == nil {
		return nil, problem.New(problem.RunnerUnavailable, "The runner of mirrors is not built into this server yet.").WithRetryAfter(30)
	}
	return r.ServersFn(ctx)
}

// TestSource implements the handler's interface.
func (r *Runtime) TestSource(ctx context.Context, src cdcstore.Source) (api.CdcSourceTest, error) {
	res, err := r.testSource(ctx, src)
	if err == nil && r.Container {
		res.Notes = append(res.Notes, NoteEgressAddressNotStable)
	}
	return res, err
}

// NoteEgressAddressNotStable is the note of a test of a source on a cluster of the Kubernetes chart or operator: the source sees the address of the leader's pod, which changes
// (design cdc-kubernetes.md section 9, item 1; an information item, never a blocker).
const NoteEgressAddressNotStable = "egress_address_not_stable"

func (r *Runtime) testSource(ctx context.Context, src cdcstore.Source) (api.CdcSourceTest, error) {
	if src.Kind == "postgres" && r.PGTestFn != nil {
		return r.PGTestFn(ctx, src)
	}
	if r.TestSourceFn == nil {
		return api.CdcSourceTest{}, problem.New(problem.RunnerUnavailable, "The runner of mirrors is not built into this server yet.").WithRetryAfter(30)
	}
	return r.TestSourceFn(ctx, src)
}

// releaseTable removes the guard of one table and gives it to the owner: the triggers on every server first, then the privileges and the owner through the router.
func (d *Driver) releaseTable(ctx context.Context, spec cdcguard.Spec, database string, servers []string, schema, name string, kind cdcguard.TableKind, owner string) error {
	rs, err := cdcguard.ReleaseSteps(spec, cdcguard.Table{Schema: schema, Name: name}, kind, owner)
	if err != nil {
		return err
	}
	var router, node []string
	for _, s := range rs {
		if s.Scope == cdcguard.ScopeEachNode {
			node = append(node, s.SQL)
		} else {
			router = append(router, s.SQL)
		}
	}
	for _, srv := range servers {
		if err := d.Nodes.Exec(ctx, database, srv, node); err != nil {
			return fmt.Errorf("releasing %s.%s on %s: %w", schema, name, srv, err)
		}
	}
	if err := d.Nodes.Router(ctx, database, router); err != nil {
		return fmt.Errorf("releasing %s.%s: %w", schema, name, err)
	}
	return nil
}

// RequireCapability refuses a source kind that needs the optional package of change data capture (Java and Debezium) when a server lacks it. A native PostgreSQL mirror needs no
// package (main-session decision of 2026-12-12), so cdc.enabled no longer asks for it; the check is made where a mirror of a Debezium kind is created or started and names the
// servers that lack the package (422 package_missing). A nil Capability answers nothing (a build or a test that has no package gate).
func (r *Runtime) RequireCapability(ctx context.Context, sourceKind string) error {
	if sourceKind == "postgres" || r.Capability == nil {
		return nil
	}
	missing, err := r.Capability(ctx)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return problem.New(problem.PackageMissing, "A mirror of a "+sourceKind+" source needs the package kingres-cdc on every server; these servers lack it: "+strings.Join(missing, ", ")+".")
	}
	return nil
}

// CheckStart answers the check of the start for the REST handler (409 preflight_stale, 422 preflight_failed or ack_required with the blockers and the open acknowledgements);
// nil CheckStartFn answers nothing and leaves the check to the task.
func (r *Runtime) CheckStart(ctx context.Context, mirrorID int64, req map[string]any) error {
	if r.CheckStartFn == nil {
		return nil
	}
	return r.CheckStartFn(ctx, mirrorID, req)
}

// RequireHost is asked where a mirror is started and a source is tested (ADR 0086). A PostgreSQL source needs no runner and is allowed everywhere, on a cluster of the Kubernetes chart
// or operator too (owner decision 7). A source of a Debezium kind needs a runner: on a cluster of the chart or operator without the sidecar of the pod (Sidecar false: the chart value
// cdc.enabled is off) it is refused with 422 not_available_in_container; and where the free memory of the runner is known and does not hold one more JVM (heap plus 512 MiB) it is
// refused with 503 runner_memory_unavailable unless its runner runs already (runnerRunning; the design of phase 25, section 13).
func (r *Runtime) RequireHost(ctx context.Context, sourceKind string, runnerRunning bool) error {
	if sourceKind == "postgres" {
		return nil
	}
	if r.Container && !r.Sidecar {
		return problem.New(problem.NotAvailableInContainer, "A mirror of a "+sourceKind+" source needs the runner sidecar, and this cluster of the Kubernetes chart or operator runs without it: switch cdc.enabled on in the chart values or the cluster resource and restart the servers (a PostgreSQL source needs no runner).")
	}
	// on Kubernetes with the sidecar: a server whose sidecar is down answers runner_unavailable before the test or the start tries to reach it (the capability gate names the servers)
	if r.Container && r.Sidecar && r.Capability != nil {
		if missing, err := r.Capability(ctx); err == nil && len(missing) > 0 {
			return problem.New(problem.RunnerUnavailable, "The runner sidecar is not ready on: "+strings.Join(missing, ", ")+".").WithRetryAfter(30)
		}
	}
	if r.FreeMemory != nil && !runnerRunning { // a mirror whose runner runs already holds its memory: asking again would count it twice
		if free, need, ok := r.FreeMemory(ctx); ok && free < need {
			return problem.New(problem.RunnerMemoryUnavailable, fmt.Sprintf("The runner has %d MiB free and one more runner needs %d MiB (the heap and a margin of 512 MiB).", free>>20, need>>20)).WithRetryAfter(60)
		}
	}
	return nil
}

// KeyRefusals implements the handler's interface.
func (r *Runtime) KeyRefusals(ctx context.Context, sourceID int64, insertOnly map[string]bool) []cdcnative.TableRefusal {
	if r.KeyRefusalsFn == nil {
		return nil
	}
	return r.KeyRefusalsFn(ctx, sourceID, insertOnly)
}
