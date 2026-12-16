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

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The snapshots of a database (phase 23, design section 12): database.snapshot.create copies the database under a closure into a private database that nobody may
// connect to (kingres_snap_<id>_<nonce>) on every group; database.snapshot.delete drops it; the expiry job deletes the snapshots that an administrator gave a date.

// The task kinds of the snapshots of a database.
const (
	KindDatabaseSnapshotCreate = task.KindDatabaseSnapshotCreate
	KindDatabaseSnapshotDelete = task.KindDatabaseSnapshotDelete
)

// The names of the steps of database.snapshot.create (12.1); the steps 3 to 7 are those of closureSteps.
const (
	stepSnapCheck  = "Check the request"
	stepSnapPlan   = "Plan the copy"
	stepSnapRecord = "Record the snapshot"
)

// The names of the steps of database.snapshot.delete (19).
const (
	stepSnapDelCheck  = "Check the snapshot"
	stepSnapDelDrop   = "Drop the copies"
	stepSnapDelRecord = "Remove the record"
)

// snapshotInput is the input of database.snapshot.create. The embedded closure input names the database that is closed (Database) and the nonce; Snapshot is the id that
// the row of the snapshot has and the private name is made from.
type snapshotInput struct {
	closureInput
	Snapshot      int64         `json:"snapshot"`
	Label         string        `json:"label"`
	Note          string        `json:"note"`
	Kind          string        `json:"kind"`
	ExpiresAt     *time.Time    `json:"expiresAt,omitempty"`
	Choices       []cloneChoice `json:"choices"`
	Servers       []string      `json:"servers,omitempty"`
	Actor         string        `json:"actor"`
	ExpectedClose int           `json:"expectedClosedSecondsMax,omitempty"`
}

// physical is the name of the snapshot on every group: the prefix, the id of the snapshot and the nonce.
func (in snapshotInput) physical() string { return snapshotName(in.Snapshot, in.Nonce) }

func snapshotName(id int64, nonce string) string {
	return importdb.SnapshotPrefix + strconv.FormatInt(id, 10) + "_" + nonce
}

// snapshotDeleteInput is the input of database.snapshot.delete. It names the snapshot and nothing of the database: a delete is not a task of the database (choice 9).
type snapshotDeleteInput struct {
	Snapshot int64  `json:"snapshot"`
	Actor    string `json:"actor"`
}

func (o *Ops) snapshotCreateDefinition() task.Definition {
	steps := []task.Step{
		{Name: stepSnapCheck, Run: o.snapStepCheck},
		{Name: stepSnapPlan, Run: o.snapStepPlan},
	}
	cs := o.closureSteps(o.snapshotCopy)
	steps = append(steps, cs[:4]...)
	steps = append(steps,
		task.Step{Name: stepClosureOpen, Run: o.snapStepOpenSource},
		task.Step{Name: stepSnapRecord, Interruptible: true, Run: o.snapStepRecord},
	)
	return task.Definition{
		Kind:  KindDatabaseSnapshotCreate,
		Steps: steps,
		OnFail: func(ctx context.Context, t task.Task) {
			o.snapOnFail(ctx, t)
		},
	}
}

func (o *Ops) snapshotDeleteDefinition() task.Definition {
	return task.Definition{
		Kind: KindDatabaseSnapshotDelete,
		Steps: []task.Step{
			{Name: stepSnapDelCheck, Run: o.snapDelCheck},
			{Name: stepSnapDelDrop, Run: o.snapDelDrop},
			{Name: stepSnapDelRecord, Run: o.snapDelRecord},
		},
	}
}

// ---------------------------------------------------------------- the request (12.1, 12.4, 17.1)

// snapshotExpiry is the date an administrator gave: expireAfterDays of the request, or the setting when the request leaves it out; 0 is never.
func snapshotExpiry(req clonesnap.SnapshotRequest, s clonesnap.Settings, now time.Time) *time.Time {
	days := s.DatabaseSnapshots.ExpireAfterDays
	if req.ExpireAfterDays != nil {
		days = *req.ExpireAfterDays
	}
	if days <= 0 {
		return nil
	}
	t := now.Add(time.Duration(days) * 24 * time.Hour)
	return &t
}

// CreateDatabaseSnapshot is createDatabaseSnapshot (POST /databases/{name}/snapshots): the checks in the order of the answers they give, the plan, the limits, then the
// task database.snapshot.create.
func (o *Ops) CreateDatabaseSnapshot(ctx context.Context, req clonesnap.SnapshotRequest, actor string) (task.Task, error) {
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return task.Task{}, err
	}
	if !s.DatabaseSnapshots.Enabled {
		return task.Task{}, problem.New(problem.CloneSnapshotDisabled, "Snapshots of databases are turned off. An administrator turns them on in the settings of clone and snapshot (databaseSnapshots.enabled).")
	}
	names, err := o.databaseNames(ctx)
	if err != nil {
		return task.Task{}, err
	}
	have := false
	for _, n := range names {
		have = have || n == req.Database
	}
	if !dbNameRE.MatchString(req.Database) || protectedDB[req.Database] || !have {
		return task.Task{}, problem.New(problem.NotFound, "The database does not exist.")
	}
	var bad []problem.FieldError
	if n := len([]rune(req.Label)); n > clonesnap.SnapshotMaxLabel {
		bad = append(bad, field("/label", fmt.Sprintf("must be at most %d characters", clonesnap.SnapshotMaxLabel), "invalid"))
	}
	if n := len([]rune(req.Note)); n > clonesnap.SnapshotMaxNote {
		bad = append(bad, field("/note", fmt.Sprintf("must be at most %d characters", clonesnap.SnapshotMaxNote), "invalid"))
	}
	if req.ExpireAfterDays != nil && (*req.ExpireAfterDays < 0 || *req.ExpireAfterDays > 3650) {
		bad = append(bad, field("/expireAfterDays", "must be between 0 (never) and 3650", "invalid"))
	}
	if req.Strategy == "" {
		req.Strategy = "auto"
	}
	if req.Strategy != "auto" && req.Strategy != clonesnap.StrategyFileCopy && req.Strategy != clonesnap.StrategyWalLog {
		bad = append(bad, field("/strategy", "must be auto, fileCopy or walLog", "invalid"))
	}
	if !req.AcknowledgeClosure {
		bad = append(bad, field("/acknowledgeClosure", "must be true: the database is closed while it is copied", "required"))
	}
	if len(bad) > 0 {
		return task.Task{}, problem.Validation("The request is invalid.", bad...)
	}
	// The copy runs as the service role, so this is the one check that stops a role from copying a database it could not read (P7).
	allowed, err := o.mayCopyAs(ctx, actor, req.Database, "")
	if err != nil {
		return task.Task{}, err
	}
	if !allowed {
		return task.Task{}, problem.New(problem.Forbidden, copyForbiddenText)
	}
	if p := o.snapshotCount(ctx, req.Database, s); p != nil {
		return task.Task{}, p
	}
	plan, err := o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: req.Database, Mode: clonesnap.ModeData, Strategy: req.Strategy, skipLimit: true, snapshot: true})
	if err != nil {
		return task.Task{}, err
	}
	if len(plan.Refusals) > 0 {
		r := plan.Refusals[0]
		return task.Task{}, problem.New(problem.Code(r.Code), r.Detail)
	}
	if p := o.snapshotShare(ctx, plan, s); p != nil {
		return task.Task{}, p
	}
	if plan.Closure.EstimatedSeconds > 2*int64(req.ExpectedClosedSecondsMax) && plan.Closure.EstimatedSeconds > 0 {
		return task.Task{}, problem.New(problem.PlanChanged, fmt.Sprintf("The closed time is now estimated at %d seconds and the request confirmed %d: ask for the plan again.", plan.Closure.EstimatedSeconds, req.ExpectedClosedSecondsMax))
	}
	nonce, err := newNonce()
	if err != nil {
		return task.Task{}, err
	}
	id, err := o.nextSnapshotID(ctx)
	if err != nil {
		return task.Task{}, err
	}
	in := snapshotInput{
		closureInput: closureInput{Database: req.Database, Nonce: nonce, Reason: clonesnap.ReasonSnapshot},
		Snapshot:     id, Label: req.Label, Note: req.Note, Kind: clonesnap.SnapshotKindManual, ExpiresAt: snapshotExpiry(req, s, time.Now()),
		Actor: actor, ExpectedClose: req.ExpectedClosedSecondsMax,
	}
	for _, sv := range plan.Servers {
		in.Servers = append(in.Servers, sv.ServerID)
		for _, i := range sv.Instances {
			if i.Role == clonesnap.RolePrimary {
				in.Choices = append(in.Choices, cloneChoice{Group: i.GroupID, Server: sv.ServerID, Instance: int(i.InstanceID), Strategy: i.Strategy, Method: i.Method})
			}
		}
	}
	if len(in.Choices) == 0 {
		return task.Task{}, problem.New(problem.Unprocessable, "The plan names no primary instance.")
	}
	return o.StartTask(ctx, KindDatabaseSnapshotCreate, "database", req.Database, in, actor)
}

// nextSnapshotID takes the next id of the table, so that the private name can be made before the row is written.
func (o *Ops) nextSnapshotID(ctx context.Context) (int64, error) {
	var id int64
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT pg_catalog.nextval(pg_catalog.pg_get_serial_sequence('kingres_cp.db_snapshot', 'id'))::pg_catalog.int8`).Scan(&id)
	})
	return id, err
}

// snapshotCount is the count limit (12.4): the snapshots of the database in any state but failed.
func (o *Ops) snapshotCount(ctx context.Context, db string, s clonesnap.Settings) *problem.Problem {
	var n int
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*)::int FROM kingres_cp.db_snapshot WHERE database_name = $1 AND state <> 'failed'`, db).Scan(&n)
	}); err != nil {
		var p *problem.Problem
		if errors.As(err, &p) {
			return p
		}
		return problem.New(problem.InternalError, "The snapshots could not be counted.")
	}
	if note := clonesnap.CheckSnapshotCount(n, s.DatabaseSnapshots.MaxPerDatabase); note != nil {
		return problem.New(problem.SnapshotLimit, note.Detail)
	}
	return nil
}

// snapshotHeld is what the snapshots of every database hold, per group (the sizes recorded at their copies), for the share limit.
func (o *Ops) snapshotHeld(ctx context.Context) (map[int32]int64, error) {
	held := map[int32]int64{}
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT sizes FROM kingres_cp.db_snapshot WHERE state <> 'failed'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			for g, b := range sizesOf(raw) {
				held[g] += b.Bytes
			}
		}
		return rows.Err()
	})
	return held, err
}

// snapshotShare is the share limit (12.4) on the plan's instances.
func (o *Ops) snapshotShare(ctx context.Context, plan clonesnap.Plan, s clonesnap.Settings) *problem.Problem {
	held, err := o.snapshotHeld(ctx)
	if err != nil {
		return problem.New(problem.InternalError, "The snapshots could not be summed.")
	}
	if note := clonesnap.CheckSnapshotShare(plan, held, s.DatabaseSnapshots.MaxBytesPercent); note != nil {
		return problem.New(problem.SnapshotLimit, note.Detail)
	}
	return nil
}

// snapSize is what a snapshot's `sizes` document keeps for a group: the instance and the server that copied it, the size of the source then, and of the copy.
type snapSize struct {
	Instance int    `json:"instance"`
	Server   string `json:"server"`
	Source   int64  `json:"source"`
	Bytes    int64  `json:"bytes"`
}

func sizesOf(raw []byte) map[int32]snapSize {
	m := map[string]snapSize{}
	_ = json.Unmarshal(raw, &m)
	out := make(map[int32]snapSize, len(m))
	for k, v := range m {
		if g, err := strconv.ParseInt(k, 10, 32); err == nil {
			out[int32(g)] = v
		}
	}
	return out
}

// ---------------------------------------------------------------- database.snapshot.create

func (o *Ops) snapInputOf(env *task.Env) (snapshotInput, error) {
	in, err := inputOf[snapshotInput](env.Task)
	if err != nil {
		return in, err
	}
	if !dbNameRE.MatchString(in.Database) || protectedDB[in.Database] || in.Source != "" || !nonceFormat(in.Nonce) || in.Snapshot < 1 ||
		(in.Kind != clonesnap.SnapshotKindManual && in.Kind != clonesnap.SnapshotKindBeforeGoBack) {
		return in, closureErr(problem.ValidationFailed, false, "the task input names no database that can be snapshotted")
	}
	return in, nil
}

// snapStepCheck is "Check the request": the checks of the request again, because the world may have changed since it was made.
func (o *Ops) snapStepCheck(ctx context.Context, env *task.Env) error {
	in, err := o.snapInputOf(env)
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
	names, err := o.databaseNames(ctx)
	if err != nil {
		return err
	}
	found := false
	for _, n := range names {
		found = found || n == in.Database
	}
	if !found {
		return closureErr(problem.NotFound, false, "the database %s does not exist", in.Database)
	}
	if rec, err := o.readClosure(ctx, in.Database); err != nil {
		return err
	} else if rec != nil && rec.Task != env.Task.ID {
		return closureErr(problem.DatabaseClosed, false, "the database is closed by task %d", rec.Task)
	}
	if len(in.Choices) == 0 {
		return closureErr(problem.ValidationFailed, false, "the task carries no plan")
	}
	// The count again, with this task's own row (if an earlier run wrote it) not counted.
	var n int
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*)::int FROM kingres_cp.db_snapshot WHERE database_name = $1 AND state <> 'failed' AND task_id IS DISTINCT FROM $2`, in.Database, env.Task.ID).Scan(&n)
	}); err != nil {
		return err
	}
	if note := clonesnap.CheckSnapshotCount(n, s.DatabaseSnapshots.MaxPerDatabase); note != nil {
		return closureErr(problem.SnapshotLimit, false, "%s", note.Detail)
	}
	return nil
}

// snapStepPlan is "Plan the copy": the row of the snapshot, in the state creating, with its private name.
func (o *Ops) snapStepPlan(ctx context.Context, env *task.Env) error {
	in, err := o.snapInputOf(env)
	if err != nil {
		return err
	}
	phys := in.physical()
	err = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.db_snapshot (id, database_name, label, kind, state, physical_name, marker, taken_by, task_id, expires_at, note) OVERRIDING SYSTEM VALUE
			SELECT $1, $2, $3, $4, 'creating', $5, $6, $7, $8, $9, $10 WHERE NOT EXISTS (SELECT 1 FROM kingres_cp.db_snapshot WHERE id = $1)`,
			in.Snapshot, in.Database, in.Label, in.Kind, phys, importdb.Marker(phys), in.Actor, env.Task.ID, in.ExpiresAt, in.Note)
		return err
	})
	if err != nil {
		return err
	}
	return env.SetDetail(ctx, fmt.Sprintf("%d groups, snapshot %d as %s", len(in.Choices), in.Snapshot, phys))
}

// snapshotCopy is the copy of one group during phase C: it reads the size of the source (the figure of the check), then makes the snapshot on the instance. A copy that
// is cancelled (the watch, a cancel of the task) is also cancelled on the instance by name.
func (o *Ops) snapshotCopy(ctx context.Context, env *task.Env, g closureGroup) error {
	in, err := o.snapInputOf(env)
	if err != nil {
		return err
	}
	ch, ok := in.choice(g.Server, g.Instance)
	if !ok {
		return closureErr(problem.LayoutChanged, true, "the plan has no strategy for instance %d of server %s", g.Instance, g.Server)
	}
	net := o.closureNet()
	phys := in.physical()
	src, err := net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepInspect, Database: in.Database})
	if err != nil {
		return err
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return err
	}
	r, err := net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepCopy, Database: in.Database,
		Params: clonesnap.StepParams{Private: phys, Strategy: ch.Strategy, Method: ch.Method, WaitSeconds: s.Clone.QuietSeconds}})
	if err != nil {
		if ctx.Err() != nil {
			_, _ = net.Step(context.WithoutCancel(ctx), g, clonesnap.StepRequest{Kind: clonesnap.StepCancelCopy, Database: in.Database, Params: clonesnap.StepParams{Private: phys}})
		}
		return err
	}
	b, _ := json.Marshal(snapSize{Instance: g.Instance, Server: g.Server, Source: src.Size, Bytes: r.Size})
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.db_snapshot SET sizes = sizes || pg_catalog.jsonb_build_object($2::text, $3::jsonb) WHERE id = $1`, in.Snapshot, strconv.Itoa(int(g.Group)), string(b))
		return err
	})
}

// snapStepOpenSource is "Open the source" (phase D): the stored fingerprint of the closure goes into the row (the topology a going back is compared with, 8.3) and the
// closed time with it; then the database is reopened.
func (o *Ops) snapStepOpenSource(ctx context.Context, env *task.Env) error {
	in, err := o.snapInputOf(env)
	if err != nil {
		return err
	}
	e, err := o.newClosureEngine(env.Task)
	if err != nil {
		return err
	}
	rec, err := o.readClosure(ctx, e.db)
	if err != nil {
		return err
	}
	if rec == nil || rec.Task != e.task {
		return nil // the source was opened by an earlier run of this step
	}
	o.Fault.ClosurePoint(faultClosureOpenBefore)
	fp, _ := json.Marshal(rec.FP.Stored())
	ms := int(time.Since(rec.ClosedAt) / time.Millisecond)
	if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.db_snapshot SET topology = $2::jsonb, closed_ms = $3 WHERE id = $1`, in.Snapshot, string(fp), ms)
		return err
	}); err != nil {
		return err
	}
	return e.Reopen(ctx)
}

// snapStepRecord is "Record the snapshot": the checks of the copies (it exists on every group with the marker, accepts no connection, and is the size of the source), the
// settings and the extensions of the database as they are now, and the state ready.
func (o *Ops) snapStepRecord(ctx context.Context, env *task.Env) error {
	in, err := o.snapInputOf(env)
	if err != nil {
		return err
	}
	phys := in.physical()
	var raw []byte
	var state string
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT sizes, state FROM kingres_cp.db_snapshot WHERE id = $1`, in.Snapshot).Scan(&raw, &state)
	}); err != nil {
		return err
	}
	if state == clonesnap.SnapshotReady {
		return nil
	}
	net := o.closureNet()
	groups, err := o.snapshotGroups(ctx, net, in.Snapshot)
	if err != nil {
		return err
	}
	sizes := sizesOf(raw)
	marker := importdb.Marker(phys)
	res, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepInspect, Database: phys})
	})
	if err != nil {
		return err
	}
	for _, g := range groups {
		r := res[g.Group]
		switch {
		case !r.Exists:
			return closureErr(problem.Unprocessable, false, "the snapshot does not exist on group %d (server %s)", g.Group, g.Server)
		case r.Comment == nil || *r.Comment != marker:
			return closureErr(problem.Unprocessable, false, "the snapshot on group %d does not carry the marker of this task", g.Group)
		case r.AllowConn:
			return closureErr(problem.Unprocessable, false, "the snapshot on group %d accepts connections", g.Group)
		}
		sz, ok := sizes[g.Group]
		if !ok {
			return closureErr(problem.Unprocessable, false, "the copy of group %d was not recorded", g.Group)
		}
		if !sizesAgree(sz.Source, r.Size) {
			return closureErr(problem.Unprocessable, false, "the snapshot on group %d is %d bytes and the source was %d: a copy that differs by more than 1 percent is not trusted", g.Group, r.Size, sz.Source)
		}
	}
	settings := o.snapshotSettings(ctx, in.Database)
	err = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.db_snapshot SET state = 'ready', taken_at = now(), settings = $2::jsonb WHERE id = $1`, in.Snapshot, settings)
		return err
	})
	if err == nil {
		o.auditSnapshotEnd(ctx, env.Task, in, true)
	}
	return err
}

// snapshotGroups is the primary of each group now. It does not compare the fingerprint of the closure: the closure is over, and the copies are on whichever instance
// held the primary when they were made (a failover since then moved the primary, the copy follows it by replay, P6).
func (o *Ops) snapshotGroups(ctx context.Context, net closureNet, _ int64) ([]closureGroup, error) {
	now, err := net.Topology(ctx)
	if err != nil {
		return nil, err
	}
	return now.groups(), nil
}

// snapshotSettings is the JSON document of the settings of the database as they are now (the registry row and the extensions with their versions): what 13.2 compares a
// going back with. A part that cannot be read is left out; the going back then refuses on the part it cannot compare.
func (o *Ops) snapshotSettings(ctx context.Context, db string) string {
	doc := map[string]any{}
	_ = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.to_jsonb(s) - 'created_at' - 'created_by' FROM kingres_cp.database_setting s WHERE database_name = $1`, db).Scan(&raw); err == nil {
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil {
				doc["registry"] = m
			}
		}
		return nil
	})
	if o.Service != nil {
		if c, err := o.Service.ServiceConn(ctx, db); err == nil {
			rows, qerr := c.Query(ctx, `SELECT extname::pg_catalog.text, extversion::pg_catalog.text FROM pg_catalog.pg_extension ORDER BY extname`)
			if qerr == nil {
				ext := map[string]string{}
				for rows.Next() {
					var n, v string
					if rows.Scan(&n, &v) == nil {
						ext[n] = v
					}
				}
				rows.Close()
				doc["extensions"] = ext
			}
			_ = c.Close(context.WithoutCancel(ctx))
		}
	}
	b, _ := json.Marshal(doc)
	return string(b)
}

// snapOnFail is the OnFail hook: it reopens the source (from the record), drops the copies by their marker on every group, and leaves the row failed (the console shows
// the task that failed) or incomplete when a copy could not be removed (a server was down).
func (o *Ops) snapOnFail(ctx context.Context, t task.Task) {
	in, err := inputOf[snapshotInput](t)
	if err != nil || !nonceFormat(in.Nonce) || in.Snapshot < 1 {
		return
	}
	bg := context.WithoutCancel(ctx)
	o.closureOnFail(bg, t)
	o.auditSnapshotEnd(bg, t, in, false)
	complete := o.dropSnapshotCopies(bg, in.physical()) == nil
	state := clonesnap.SnapshotFailed
	if !complete {
		state = clonesnap.SnapshotIncomplete
	}
	_ = o.asService(bg, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(bg, `UPDATE kingres_cp.db_snapshot SET state = $2 WHERE id = $1 AND state = 'creating'`, in.Snapshot, state)
		return err
	})
}

// dropSnapshotCopies drops the private database of a snapshot on every group (the primary of each group, found now); a group that has no such database is done. The
// error is the first of the groups that could not be reached or whose drop failed.
func (o *Ops) dropSnapshotCopies(ctx context.Context, phys string) error {
	net := o.closureNet()
	topo, err := net.Topology(ctx)
	if err != nil {
		return err
	}
	_, err = onGroups(ctx, topo.groups(), func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepDropPrivate, Database: phys})
	})
	return err
}

// ---------------------------------------------------------------- database.snapshot.delete

// DeleteDatabaseSnapshot is deleteDatabaseSnapshot (DELETE /databases/{name}/snapshots/{id}?confirm=): allowed with the part off, refused only while the snapshot is being
// made or used (a going back or a clone from it is running: the exclusion rule says so and answers 409).
func (o *Ops) DeleteDatabaseSnapshot(ctx context.Context, db string, id int64, confirm, actor string) (task.Task, error) {
	snap, err := o.snapshotRow(ctx, db, id)
	if err != nil {
		return task.Task{}, err
	}
	want := snap.Label
	if want == "" {
		want = strconv.FormatInt(id, 10)
	}
	if confirm != want && confirm != strconv.FormatInt(id, 10) {
		return task.Task{}, problem.Validation("The request is invalid.", field("confirm", "must be the label of the snapshot, or its id when it has none", "invalid"))
	}
	if snap.State == clonesnap.SnapshotCreating {
		if snap.TaskID != nil {
			if active, err := o.taskIsActive(ctx, *snap.TaskID); err == nil && active {
				return task.Task{}, problem.New(problem.DatabaseTaskRunning, fmt.Sprintf("Task %d is still making the snapshot; cancel it first.", *snap.TaskID))
			}
		}
	}
	return o.startSnapshotDelete(ctx, id, actor)
}

func (o *Ops) startSnapshotDelete(ctx context.Context, id int64, actor string) (task.Task, error) {
	return o.StartTask(ctx, KindDatabaseSnapshotDelete, "snapshot", "db:"+strconv.FormatInt(id, 10), snapshotDeleteInput{Snapshot: id, Actor: actor}, actor)
}

func (o *Ops) snapDelCheck(ctx context.Context, env *task.Env) error {
	in, err := inputOf[snapshotDeleteInput](env.Task)
	if err != nil || in.Snapshot < 1 {
		return closureErr(problem.ValidationFailed, false, "the task input names no snapshot")
	}
	var n int
	if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.db_snapshot SET state = 'deleting' WHERE id = $1`, in.Snapshot)
		n = int(tag.RowsAffected())
		return err
	}); err != nil {
		return err
	}
	if n == 0 {
		return closureErr(problem.NotFound, false, "the snapshot %d does not exist", in.Snapshot)
	}
	return nil
}

// snapDelDrop drops the snapshot on every group. A group that is not in the topology any more (its server left the cluster) is skipped and named in the detail; a server
// that is in the topology and cannot be reached stops the task, retryable.
func (o *Ops) snapDelDrop(ctx context.Context, env *task.Env) error {
	in, err := inputOf[snapshotDeleteInput](env.Task)
	if err != nil {
		return err
	}
	var phys string
	var topo []byte
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT physical_name, topology FROM kingres_cp.db_snapshot WHERE id = $1`, in.Snapshot).Scan(&phys, &topo)
	}); err != nil {
		return err
	}
	if err := o.dropSnapshotCopies(ctx, phys); err != nil {
		return err
	}
	var stored clonesnap.Fingerprint
	_ = json.Unmarshal(topo, &stored)
	now, err := o.closureNet().Topology(ctx)
	if err != nil {
		return err
	}
	have := map[int32]bool{}
	for _, g := range now.groups() {
		have[g.Group] = true
	}
	var left []string
	for _, p := range stored.Primaries {
		if !have[p.Group] {
			left = append(left, fmt.Sprintf("group %d (server %s)", p.Group, p.Server))
		}
	}
	sort.Strings(left)
	if len(left) > 0 {
		return env.SetDetail(ctx, "dropped; not reached, no longer in the cluster: "+strings.Join(left, ", "))
	}
	return env.SetDetail(ctx, "dropped on every group")
}

func (o *Ops) snapDelRecord(ctx context.Context, env *task.Env) error {
	in, err := inputOf[snapshotDeleteInput](env.Task)
	if err != nil {
		return err
	}
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.db_snapshot WHERE id = $1`, in.Snapshot)
		return err
	})
}

// ---------------------------------------------------------------- reading and changing the rows

const snapshotColumns = `id, database_name, label, note, kind, state, taken_at, taken_by, expires_at, closed_ms, task_id, sizes, topology, settings, created_at`

func scanSnapshot(row pgx.Row, withSettings bool) (api.DatabaseSnapshot, clonesnap.Fingerprint, error) {
	var s api.DatabaseSnapshot
	var sizes, topo, settings []byte
	var takenAt, expires *time.Time
	if err := row.Scan(&s.ID, &s.DatabaseName, &s.Label, &s.Note, &s.Kind, &s.State, &takenAt, &s.TakenBy, &expires, &s.ClosedMilliseconds, &s.TaskID, &sizes, &topo, &settings, &s.CreatedAt); err != nil {
		return s, clonesnap.Fingerprint{}, err
	}
	s.TakenAt, s.ExpiresAt = takenAt, expires
	var fp clonesnap.Fingerprint
	_ = json.Unmarshal(topo, &fp)
	s.Sizes = []api.DatabaseSnapshotSize{}
	for g, v := range sizesOf(sizes) {
		s.Sizes = append(s.Sizes, api.DatabaseSnapshotSize{GroupID: g, InstanceID: int32(v.Instance), ServerID: v.Server, Bytes: v.Bytes})
		s.TotalBytes += v.Bytes
	}
	sort.Slice(s.Sizes, func(a, b int) bool { return s.Sizes[a].GroupID < s.Sizes[b].GroupID })
	s.Topology = api.DatabaseSnapshotTopology{Groups: len(fp.Primaries), Servers: append([]string{}, fp.Normalize().Servers...), CatalogTerm: fp.Term}
	if withSettings {
		var doc struct {
			Extensions map[string]string `json:"extensions"`
		}
		_ = json.Unmarshal(settings, &doc)
		for n, v := range doc.Extensions {
			s.Extensions = append(s.Extensions, n+" "+v)
		}
		sort.Strings(s.Extensions)
	}
	s.CannotGoBackBecause = []string{}
	return s, fp, nil
}

// snapshotRow reads one snapshot of the database (404 when there is none: the database may be gone, the row is found by its recorded name).
func (o *Ops) snapshotRow(ctx context.Context, db string, id int64) (api.DatabaseSnapshot, error) {
	var out api.DatabaseSnapshot
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		s, _, err := scanSnapshot(tx.QueryRow(ctx, `SELECT `+snapshotColumns+` FROM kingres_cp.db_snapshot WHERE id = $1 AND database_name = $2`, id, db), true)
		out = s
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, problem.New(problem.NotFound, "The snapshot does not exist.")
	}
	return out, err
}

// withGoBack fills canGoBack and its reasons from the topology now (13.2: the checks that read the row and the topology; the others are the plan's of the going back).
func (o *Ops) withGoBack(ctx context.Context, items []api.DatabaseSnapshot, fps map[int64]clonesnap.Fingerprint) {
	if len(items) == 0 {
		return
	}
	topo, err := o.closureNet().Topology(ctx)
	for i := range items {
		if err != nil {
			items[i].CanGoBack, items[i].CannotGoBackBecause = false, []string{"server_unreachable"}
			continue
		}
		ok, because := clonesnap.SnapshotCanGoBack(items[i].State, fps[items[i].ID], topo.FP)
		items[i].CanGoBack, items[i].CannotGoBackBecause = ok, because
	}
}

// GetDatabaseSnapshot is getDatabaseSnapshot.
func (o *Ops) GetDatabaseSnapshot(ctx context.Context, db string, id int64) (api.DatabaseSnapshot, error) {
	var out api.DatabaseSnapshot
	var fp clonesnap.Fingerprint
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var err error
		out, fp, err = scanSnapshot(tx.QueryRow(ctx, `SELECT `+snapshotColumns+` FROM kingres_cp.db_snapshot WHERE id = $1 AND database_name = $2`, id, db), true)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, problem.New(problem.NotFound, "The snapshot does not exist.")
	}
	if err != nil {
		return out, err
	}
	one := []api.DatabaseSnapshot{out}
	o.withGoBack(ctx, one, map[int64]clonesnap.Fingerprint{id: fp})
	return one[0], nil
}

// ListDatabaseSnapshots is listDatabaseSnapshots: the snapshots of the database, the newest first (at most 50), with the limits of 12.4 against what it holds.
func (o *Ops) ListDatabaseSnapshots(ctx context.Context, db string) (api.DatabaseSnapshotList, error) {
	out := api.DatabaseSnapshotList{Items: []api.DatabaseSnapshot{}}
	fps := map[int64]clonesnap.Fingerprint{}
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+snapshotColumns+` FROM kingres_cp.db_snapshot WHERE database_name = $1 ORDER BY id DESC LIMIT $2`, db, clonesnap.SnapshotMaxPerList)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			s, fp, err := scanSnapshot(rows, false)
			if err != nil {
				return err
			}
			fps[s.ID] = fp
			out.Items = append(out.Items, s)
		}
		return rows.Err()
	})
	if err != nil {
		return out, err
	}
	if len(out.Items) == 0 {
		names, nerr := o.databaseNames(ctx)
		if nerr != nil {
			return out, nerr
		}
		found := false
		for _, n := range names {
			found = found || n == db
		}
		if !found {
			return out, problem.New(problem.NotFound, "The database does not exist.")
		}
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return out, err
	}
	out.Limits = api.DatabaseSnapshotLimits{MaxPerDatabase: s.DatabaseSnapshots.MaxPerDatabase, MaxBytesPercent: s.DatabaseSnapshots.MaxBytesPercent}
	for _, it := range out.Items {
		if it.State != clonesnap.SnapshotFailed {
			out.Limits.Count++
			out.Limits.TotalBytes += it.TotalBytes
		}
	}
	o.withGoBack(ctx, out.Items, fps)
	return out, nil
}

// UpdateDatabaseSnapshot is updateDatabaseSnapshot: the label, the note and the expiry (an administrator gives a date; null clears it).
func (o *Ops) UpdateDatabaseSnapshot(ctx context.Context, db string, id int64, u clonesnap.SnapshotUpdate) (api.DatabaseSnapshot, error) {
	var bad []problem.FieldError
	if u.Label != nil && len([]rune(*u.Label)) > clonesnap.SnapshotMaxLabel {
		bad = append(bad, field("/label", fmt.Sprintf("must be at most %d characters", clonesnap.SnapshotMaxLabel), "invalid"))
	}
	if u.Note != nil && len([]rune(*u.Note)) > clonesnap.SnapshotMaxNote {
		bad = append(bad, field("/note", fmt.Sprintf("must be at most %d characters", clonesnap.SnapshotMaxNote), "invalid"))
	}
	var expires *time.Time
	if u.ExpiresSet && u.ExpiresAt != nil {
		t, err := time.Parse(time.RFC3339, *u.ExpiresAt)
		if err != nil {
			bad = append(bad, field("/expiresAt", "must be a time in RFC 3339 or null", "invalid"))
		} else {
			expires = &t
		}
	}
	if u.Label == nil && u.Note == nil && !u.ExpiresSet {
		bad = append(bad, field("/", "at least one of label, note and expiresAt is required", "required"))
	}
	if len(bad) > 0 {
		return api.DatabaseSnapshot{}, problem.Validation("The request is invalid.", bad...)
	}
	if _, err := o.snapshotRow(ctx, db, id); err != nil {
		return api.DatabaseSnapshot{}, err
	}
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.db_snapshot SET label = coalesce($3, label), note = coalesce($4, note),
			expires_at = CASE WHEN $5::boolean THEN $6::timestamptz ELSE expires_at END WHERE id = $1 AND database_name = $2`, id, db, u.Label, u.Note, u.ExpiresSet, expires)
		return err
	})
	if err != nil {
		return api.DatabaseSnapshot{}, err
	}
	return o.GetDatabaseSnapshot(ctx, db, id)
}

// SnapshotCounts is the number of snapshots of each database (the field snapshotCount of listDatabases and getDatabase); a snapshot that failed is not counted.
func (o *Ops) SnapshotCounts(ctx context.Context) map[string]int {
	out := map[string]int{}
	_ = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT database_name, count(*)::int FROM kingres_cp.db_snapshot WHERE state <> 'failed' GROUP BY database_name`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			var c int
			if err := rows.Scan(&n, &c); err != nil {
				return err
			}
			out[n] = c
		}
		return rows.Err()
	})
	return out
}

// ---------------------------------------------------------------- the expiry job (12.4)

// ExpireSnapshots runs expireSnapshots and returns the id of the snapshot it started to delete, or 0.
func (o *Ops) ExpireSnapshots(ctx context.Context, now time.Time) (int64, error) {
	t, err := o.expireSnapshots(ctx, now)
	if err != nil || t.ID == 0 {
		return 0, err
	}
	in, err := inputOf[snapshotDeleteInput](t)
	return in.Snapshot, err
}

// expireSnapshots is the one job of the expiry: only while the part is on, it deletes at most one snapshot per tick, one that an administrator gave a date that has
// passed, with createdBy system, and never while a layout task, a failover or a closure is unfinished (it gives way and tries at the next tick). A snapshot with no date is
// never touched. It returns the task it started, or the zero task.
func (o *Ops) expireSnapshots(ctx context.Context, now time.Time) (task.Task, error) {
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return task.Task{}, err
	}
	if !s.DatabaseSnapshots.Enabled {
		return task.Task{}, nil
	}
	var id int64
	var dbName string
	err = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT id, database_name FROM kingres_cp.db_snapshot WHERE expires_at IS NOT NULL AND expires_at <= $1 AND state IN ('ready', 'failed', 'incomplete')
			ORDER BY expires_at, id LIMIT 1`, now).Scan(&id, &dbName)
		if errors.Is(err, pgx.ErrNoRows) {
			id = 0
			return nil
		}
		return err
	})
	if err != nil || id == 0 {
		return task.Task{}, err
	}
	blockers, err := o.closureBlockers(ctx, 0, true)
	if err != nil {
		return task.Task{}, err
	}
	if len(blockers) > 0 {
		return task.Task{}, nil
	}
	if recs, err := o.listClosures(ctx); err != nil {
		return task.Task{}, err
	} else if len(recs) > 0 {
		return task.Task{}, nil
	}
	t, err := o.startSnapshotDelete(ctx, id, "system")
	if err != nil {
		var p *problem.Problem
		if errors.As(err, &p) {
			return task.Task{}, nil // a task of the same snapshot is running, or the exclusion says wait
		}
		return task.Task{}, err
	}
	o.auditEnd(ctx, "deleteDatabaseSnapshot", "database", dbName, "system", t.ID, true, map[string]any{"database": dbName, "snapshot": id, "reason": "expired", "phase": "started"})
	return t, nil
}

func (in snapshotInput) choice(server string, instance int) (cloneChoice, bool) {
	return cloneInput{Choices: in.Choices}.choice(server, instance)
}

// ---------------------------------------------------------------- the alerts (22)

// The alerts of the snapshots of a database.
const (
	// AlertSnapshotIncomplete is a snapshot that exists on some groups and could not be removed from the others (warning; subject database:<name>|snapshot:<id>).
	AlertSnapshotIncomplete = "snapshotIncomplete"
	// AlertSnapshotExpiring is a snapshot that an administrator gave a date, 14 days or less before the date (info; subject database:<name>|snapshot:<id>). A snapshot made before a going
	// back has no date unless an administrator gave it one, so it is never warned of by the system (C-j).
	AlertSnapshotExpiring = "snapshotExpiring"
	// AlertSnapshotSpaceHigh is the snapshots of a group holding 80 percent or more of databaseSnapshots.maxBytesPercent of the fullest disk of the group (warning; subject
	// group:<id>).
	AlertSnapshotSpaceHigh = "snapshotSpaceHigh"
	// AlertSnapshotKeptStateOld is a state kept before a going back (kind beforeGoBack) that is older than 90 days and still holds a full copy (info; subject
	// database:<name>|snapshot:<id>). It only tells; nothing is deleted.
	AlertSnapshotKeptStateOld = "snapshotKeptStateOld"
	snapshotExpiringDays      = 14
	snapshotKeptStateOldDays  = 90
)

var snapshotAlertKinds = []string{AlertSnapshotIncomplete, AlertSnapshotExpiring, AlertSnapshotSpaceHigh, AlertSnapshotKeptStateOld}

// CheckSnapshotAlerts raises and clears the four alerts of the snapshots from the rows of the snapshots. It is one read of the table; the space alert also asks the storage
// report once, and only while a snapshot exists and the part is on.
func (o *Ops) CheckSnapshotAlerts(ctx context.Context, sink partsched.Alerts, now time.Time) error {
	type row struct {
		id      int64
		db      string
		kind    string
		state   string
		exp     *time.Time
		created time.Time
		sizes   []byte
	}
	var rows []row
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rs, err := tx.Query(ctx, `SELECT id, database_name, kind, state, expires_at, created_at, sizes FROM kingres_cp.db_snapshot WHERE state IN ('incomplete', 'ready') ORDER BY id`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.id, &r.db, &r.kind, &r.state, &r.exp, &r.created, &r.sizes); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	}); err != nil {
		return err
	}
	want := map[string]map[string]string{}
	for _, k := range snapshotAlertKinds {
		want[k] = map[string]string{}
	}
	held := map[int32]int64{}
	for _, r := range rows {
		subj := "database:" + api.SubjectEscape(r.db) + "|snapshot:" + strconv.FormatInt(r.id, 10)
		if r.state == clonesnap.SnapshotIncomplete {
			want[AlertSnapshotIncomplete][subj] = fmt.Sprintf("Snapshot %d of database %s exists on some servers and could not be removed from the others. Deleting it again finishes the removal.", r.id, r.db)
		}
		if r.state == clonesnap.SnapshotReady && r.exp != nil && r.exp.Sub(now) <= snapshotExpiringDays*24*time.Hour {
			want[AlertSnapshotExpiring][subj] = fmt.Sprintf("Snapshot %d of database %s will be deleted at %s. Clear its date to keep it.", r.id, r.db, r.exp.UTC().Format(time.RFC3339))
		}
		if r.state == clonesnap.SnapshotReady && r.kind == clonesnap.SnapshotKindBeforeGoBack && now.Sub(r.created) > snapshotKeptStateOldDays*24*time.Hour {
			want[AlertSnapshotKeptStateOld][subj] = fmt.Sprintf("The state of database %s kept before a going back (snapshot %d) is older than %d days and still holds a full copy on every server. Delete it when it is no longer needed.", r.db, r.id, snapshotKeptStateOldDays)
		}
		for g, b := range sizesOf(r.sizes) {
			held[g] += b.Bytes
		}
	}
	spaceChecked := false
	if len(rows) > 0 {
		if s, err := o.CloneSnapshotSettings(ctx); err == nil && s.DatabaseSnapshots.Enabled {
			reports, unreachable, mixed := o.collectStorageReports(ctx, sysdb.Database)
			// A server that cannot be asked leaves the alert as it is: nothing is raised or cleared from a guess.
			if len(unreachable) == 0 && len(mixed) == 0 {
				spaceChecked = true
				for _, i := range reports {
					if clonesnap.SnapshotSpaceHigh(i.DataDirTotalBytes, held[i.GroupID], s.DatabaseSnapshots.MaxBytesPercent) {
						subj := "group:" + strconv.FormatInt(int64(i.GroupID), 10)
						want[AlertSnapshotSpaceHigh][subj] = fmt.Sprintf("The snapshots of group %d hold %d bytes of the %d bytes of the data disk of instance %d on server %s, at least 80 percent of databaseSnapshots.maxBytesPercent (%d percent). Delete a snapshot or a kept state before the limit refuses new ones.", i.GroupID, held[i.GroupID], i.DataDirTotalBytes, i.InstanceID, i.ServerID, s.DatabaseSnapshots.MaxBytesPercent)
					}
				}
			}
		}
	}
	open, err := sink.Open(ctx, snapshotAlertKinds)
	if err != nil {
		return err
	}
	var first error
	for _, kind := range snapshotAlertKinds {
		sev := "info"
		if kind == AlertSnapshotIncomplete || kind == AlertSnapshotSpaceHigh {
			sev = "warning"
		}
		subjects := make([]string, 0, len(want[kind]))
		for s := range want[kind] {
			subjects = append(subjects, s)
		}
		sort.Strings(subjects)
		for _, s := range subjects {
			if err := sink.Raise(ctx, kind, sev, s, want[kind][s]); err != nil && first == nil {
				first = err
			}
		}
	}
	for _, a := range open {
		if _, ok := want[a.Kind][a.Subject]; ok {
			continue
		}
		if a.Kind == AlertSnapshotSpaceHigh && !spaceChecked && len(rows) > 0 {
			continue // not measured this time: leave it as it is
		}
		if err := sink.Clear(ctx, a.Kind, a.Subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// ListOrphanDatabaseSnapshots is listOrphanDatabaseSnapshots: the snapshots whose database no longer exists (it was dropped by SQL, or before its snapshots were deleted), the
// newest first, at most 50. They are intact on the servers; the console offers them for deletion only, so canGoBack is false with the reason database_gone (design 25).
func (o *Ops) ListOrphanDatabaseSnapshots(ctx context.Context) (api.OrphanSnapshotList, error) {
	out := api.OrphanSnapshotList{Items: []api.DatabaseSnapshot{}}
	names, err := o.databaseNames(ctx)
	if err != nil {
		return out, err
	}
	live := map[string]bool{}
	for _, n := range names {
		live[n] = true
	}
	err = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+snapshotColumns+` FROM kingres_cp.db_snapshot ORDER BY id DESC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			s, _, err := scanSnapshot(rows, false)
			if err != nil {
				return err
			}
			if live[s.DatabaseName] || len(out.Items) >= clonesnap.SnapshotMaxPerList {
				continue
			}
			s.CanGoBack, s.CannotGoBackBecause = false, []string{"database_gone"}
			out.Items = append(out.Items, s)
		}
		return rows.Err()
	})
	return out, err
}

// copyForbiddenText is the refusal of a role that may not copy a database.
const copyForbiddenText = "The role may not copy this database: it must be a superuser, or have CREATEDB and be able to act as the owner of the database (be that role, or be a member of it with INHERIT or SET). A kingres_admin that only administers the owner (ADMIN OPTION) cannot read the database, so it may not copy it either; to allow it, run GRANT <owner> TO <role> WITH INHERIT TRUE (or WITH SET TRUE)."

// mayCopyAs says whether the role may make a copy of the database (a snapshot, a clone, the going back to a snapshot): it is a superuser, or it has CREATEDB and
// acts as the owner of the database and, for a clone, as the owner of the new database (newOwner, "" for no other owner). The copy runs as the service role, so this is the one
// check that stops a role from copying a database it could not read (P7). A role acts as another only when it can use it (pg_has_role USAGE: it is that role, or a member
// that inherits it or can SET ROLE to it). A membership with ADMIN OPTION alone does not count: the control plane gives every kingres_admin only that on the roles that it
// makes, and such a role cannot read the tables of the owner, so letting it copy them would give it the data through the service role.
func (o *Ops) mayCopyAs(ctx context.Context, actor, database, newOwner string) (bool, error) {
	// USAGE is the INHERIT of the membership and SET is its SET option (PostgreSQL 16 and later): either one lets the role act as the other
	const acts = `(pg_catalog.pg_has_role(r.oid, %[1]s, 'USAGE') OR pg_catalog.pg_has_role(r.oid, %[1]s, 'SET'))`
	q := `SELECT coalesce((SELECT r.rolsuper OR (r.rolcreatedb AND ` + fmt.Sprintf(acts, "d.datdba")
	args := []any{actor, database}
	from := `FROM pg_catalog.pg_roles r, pg_catalog.pg_database d`
	if newOwner != "" {
		q += ` AND ` + fmt.Sprintf(acts, "o.oid")
		from += `, pg_catalog.pg_roles o`
		args = append(args, newOwner)
	}
	q += `) ` + from + ` WHERE r.rolname = $1::pg_catalog.text AND d.datname = $2::pg_catalog.text::pg_catalog.name`
	if newOwner != "" {
		q += ` AND o.rolname = $3::pg_catalog.text`
	}
	q += `), false)`
	var allowed bool
	err := o.asServiceRO(ctx, "postgres", func(tx pgx.Tx) error { return tx.QueryRow(ctx, q, args...).Scan(&allowed) })
	return allowed, err
}
