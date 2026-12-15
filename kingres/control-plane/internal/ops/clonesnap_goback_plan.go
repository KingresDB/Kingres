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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The request and the plan of a going back to a snapshot of a database (phase 23, design sections 13.1, 13.2 and 17): the checks that are made before anything is closed.
// The plan and the first step of the task run the same ones.

// goBackSwapSeconds is the estimate of the closed window of a going back that only renames: the checks and the renames hold the closure, nothing is copied (13.1).
const goBackSwapSeconds = 8

// The codes of the checks of 13.2 that the plan lists (the others are the codes of the refusals of the copy methods).
const (
	checkSnapshotNotReady = "snapshot_not_ready"
	checkTopologyChanged  = "topology_changed"
	checkSettingsChanged  = "settings_changed"
	checkLedgerInUse      = "ledger_in_use"
	checkLogicalSlots     = "logical_slots_present"
	checkSourceFree       = "source_busy"
	checkNotClosed        = "database_closed"
)

// goBackRow is a snapshot as the going back reads it: the list item, its private name, the stored fingerprint, the settings that were recorded and the sizes per group.
type goBackRow struct {
	Snap     api.DatabaseSnapshot
	FP       clonesnap.Fingerprint
	Physical string
	Settings clonesnap.SettingsOfDatabase
	Sizes    map[int32]snapSize
}

func (o *Ops) goBackRowOf(ctx context.Context, db string, id int64) (goBackRow, error) {
	var r goBackRow
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		s, fp, err := scanSnapshot(tx.QueryRow(ctx, `SELECT `+snapshotColumns+` FROM kingres_cp.db_snapshot WHERE id = $1 AND database_name = $2`, id, db), true)
		if err != nil {
			return err
		}
		r.Snap, r.FP = s, fp
		var settings, sizes []byte
		if err := tx.QueryRow(ctx, `SELECT physical_name, settings, sizes FROM kingres_cp.db_snapshot WHERE id = $1`, id).Scan(&r.Physical, &settings, &sizes); err != nil {
			return err
		}
		r.Settings, _ = settingsOfDoc(settings)
		r.Sizes = sizesOf(sizes)
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return r, problem.New(problem.NotFound, "The snapshot does not exist.")
	}
	return r, err
}

// settingsOfDoc reads the document that snapshotSettings writes: the registry row and the extensions with their versions.
func settingsOfDoc(raw []byte) (clonesnap.SettingsOfDatabase, error) {
	var doc struct {
		Registry struct {
			Sharding bool   `json:"sharding_enabled"`
			Buckets  *int   `json:"bucket_count"`
			Ledger   string `json:"ledger_mode"`
		} `json:"registry"`
		Extensions map[string]string `json:"extensions"`
	}
	var out clonesnap.SettingsOfDatabase
	if err := json.Unmarshal(raw, &doc); err != nil {
		return out, err
	}
	out.Sharding, out.LedgerMode, out.Extensions = doc.Registry.Sharding, doc.Registry.Ledger, doc.Extensions
	if doc.Registry.Buckets != nil {
		out.Buckets = *doc.Registry.Buckets
	}
	if out.Extensions == nil {
		out.Extensions = map[string]string{}
	}
	return out, nil
}

// gbInspect reads the database name on the primary of every group, with its properties when asked.
func (o *Ops) gbInspect(ctx context.Context, net closureNet, groups []closureGroup, name string, props bool) (map[int32]clonesnap.StepResult, error) {
	return onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepInspect, Database: name, Params: clonesnap.StepParams{WithProps: props}})
	})
}

// snapshotReadyCheck is the check snapshot_not_ready of 13.2, which a clone from a snapshot makes too: the snapshot is ready on the row, and a database of its name with its
// marker, accepting no connection, exists on every group.
func (o *Ops) snapshotReadyCheck(ctx context.Context, net closureNet, groups []closureGroup, row goBackRow) (bool, string) {
	snaps, serr := o.gbInspect(ctx, net, groups, row.Physical, false)
	switch {
	case row.Snap.State != clonesnap.SnapshotReady:
		return false, "the snapshot is " + row.Snap.State + ", not ready"
	case serr != nil:
		return false, "the snapshot could not be read on every group: " + serr.Error()
	}
	bad := []string{}
	for _, g := range groups {
		r := snaps[g.Group]
		switch {
		case !r.Exists:
			bad = append(bad, fmt.Sprintf("group %d: the database %s does not exist", g.Group, row.Physical))
		case r.AllowConn || r.Comment == nil || *r.Comment != markerOf(row.Physical):
			bad = append(bad, fmt.Sprintf("group %d: the database %s is not a hidden snapshot that this cluster made", g.Group, row.Physical))
		}
	}
	if len(bad) > 0 {
		return false, strings.Join(bad, "; ")
	}
	return true, "the snapshot exists on every group"
}

// snapshotTopologyCheck is the check topology_changed of 13.2 (and of a clone from a snapshot, whose catalog would name old primaries): the stored fingerprint of the snapshot
// against the topology now. The map version is not compared (C-k).
func snapshotTopologyCheck(row goBackRow, topo closureTopo) (bool, string) {
	if len(row.FP.Nodes) == 0 {
		return false, "the snapshot has no stored topology"
	}
	if d := row.FP.Stored().Diff(topo.FP.Stored(), false); len(d) > 0 {
		return false, strings.Join(d, "; ")
	}
	return true, "the cluster is as it was when the snapshot was taken"
}

// goBackBase are the checks of 13.2 that every method makes, in the order of the table: each is a row with its code, whether it passed and why not. A check that cannot
// be made because a server cannot be asked fails with server_unreachable.
func (o *Ops) goBackBase(ctx context.Context, db string, row goBackRow, ack []string) (checks []api.GoBackCheck, live map[int32]clonesnap.StepResult, topo closureTopo, err error) {
	add := func(code string, ok bool, detail string) {
		checks = append(checks, api.GoBackCheck{Code: code, OK: ok, Detail: detail})
	}
	net := o.closureNet()
	topo, err = net.Topology(ctx)
	if err != nil {
		return nil, nil, topo, err
	}
	groups := topo.groups()
	// snapshot_not_ready: the snapshot is ready on the row, and a database of its name with its marker, accepting no connection, exists on every group.
	ok, detail := o.snapshotReadyCheck(ctx, net, groups, row)
	add(checkSnapshotNotReady, ok, detail)
	// topology_changed: the stored fingerprint against the live one (the map version is not compared, C-k).
	ok, detail = snapshotTopologyCheck(row, topo)
	add(checkTopologyChanged, ok, detail)
	// settings_changed: the sharding, the bucket count, the ledger mode and every extension with its version.
	liveDoc := o.snapshotSettings(ctx, db)
	liveSet, _ := settingsOfDoc([]byte(liveDoc))
	if d := clonesnap.SettingsDifferences(row.Settings, liveSet); len(d) > 0 {
		add(checkSettingsChanged, false, strings.Join(d, "; "))
	} else {
		add(checkSettingsChanged, true, "the settings and the extensions are as they were")
	}
	// ledger_in_use: the live database or the snapshot has the extension (7.4, C-c).
	_, liveLedger := liveSet.Extensions[extguard.Ledger]
	_, snapLedger := row.Settings.Extensions[extguard.Ledger]
	switch {
	case liveLedger || snapLedger:
		add(checkLedgerInUse, false, "the database or the snapshot has the ledger extension; going back is refused for it")
	default:
		add(checkLedgerInUse, true, "no ledger extension")
	}
	// logical_slots_present: a slot or a subscription ties the live database on any primary (P11); the request may acknowledge it.
	live, lerr := o.gbInspect(ctx, net, groups, db, true)
	if lerr != nil {
		add(checkLogicalSlots, false, "the live database could not be read on every group: "+lerr.Error())
	} else {
		var slots []string
		for _, g := range groups {
			for _, s := range live[g.Group].LogicalSlots {
				slots = append(slots, fmt.Sprintf("%s (group %d)", s, g.Group))
			}
		}
		acked := false
		for _, a := range ack {
			acked = acked || a == clonesnap.AckLogicalSlotsLeft
		}
		switch {
		case len(slots) == 0:
			add(checkLogicalSlots, true, "no logical slot or subscription")
		case acked:
			add(checkLogicalSlots, true, "acknowledged: "+strings.Join(slots, ", "))
		default:
			add(checkLogicalSlots, false, "a logical consumer would be left reading a database that no longer has the name: "+strings.Join(slots, ", ")+"; the request may carry acknowledge logicalSlotsLeft")
		}
	}
	// database_closed and source_busy: a closure, a failover, a switchover or a layout task (5.4).
	if rec, rerr := o.readClosure(ctx, db); rerr != nil {
		return checks, live, topo, rerr
	} else if rec != nil {
		add(checkNotClosed, false, fmt.Sprintf("the database is closed by task %d", rec.Task))
	} else {
		add(checkNotClosed, true, "the database is open")
	}
	blockers, berr := o.closureBlockers(ctx, 0, true)
	switch {
	case berr != nil:
		return checks, live, topo, berr
	case len(blockers) > 0:
		add(checkSourceFree, false, strings.Join(blockers, "; "))
	default:
		add(checkSourceFree, true, "no failover, switchover or layout task")
	}
	return checks, live, topo, nil
}

func markerOf(name string) string { return importdb.Marker(name) }

// firstFailed is the first check that did not pass.
func firstFailed(checks []api.GoBackCheck) *api.GoBackCheck {
	for i := range checks {
		if !checks[i].OK {
			return &checks[i]
		}
	}
	return nil
}

// goBackCopyFacts is what the copy methods need from the storage reports: the plan of copying the snapshot, the plan that sizes the old live database (the kept state), the
// snapshots that the database holds and the databases that use syncApply.
type goBackCopyFacts struct {
	Copy      clonesnap.Plan
	Live      clonesnap.Plan
	Held      map[int32]int64
	Count     int
	SyncApply []string
}

func (o *Ops) goBackCopyFacts(ctx context.Context, db string, row goBackRow, s clonesnap.Settings) (goBackCopyFacts, error) {
	var f goBackCopyFacts
	reports, unreachable, mixed := o.collectStorageReports(ctx, row.Physical)
	f.Copy = clonesnap.BuildPlan(clonesnap.PlanInput{Mode: clonesnap.ModeData, Source: row.Physical, Settings: s.Clone, Requested: "auto", Reports: reports, Unreachable: unreachable, Mixed: mixed})
	lreports, lunreachable, lmixed := o.collectStorageReports(ctx, db)
	f.Live = clonesnap.BuildPlan(clonesnap.PlanInput{Mode: clonesnap.ModeData, Source: db, Settings: s.Clone, Requested: "auto", Reports: lreports, Unreachable: lunreachable, Mixed: lmixed})
	held, err := o.snapshotHeld(ctx)
	if err != nil {
		return f, err
	}
	f.Held = held
	err = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*)::int FROM kingres_cp.db_snapshot WHERE database_name = $1 AND state <> 'failed'`, db).Scan(&f.Count); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT database_name FROM kingres_cp.database_setting WHERE durability = 'syncApply' ORDER BY database_name`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			f.SyncApply = append(f.SyncApply, "database "+n+" (durability syncApply)")
		}
		return rows.Err()
	})
	seen := map[string]bool{}
	for _, r := range append(append([]clonesnap.InstanceStorage{}, reports...), lreports...) {
		for _, n := range r.RemoteApply {
			k := fmt.Sprintf("%s on instance %d of server %s", n, r.InstanceID, r.ServerID)
			if !seen[k] {
				seen[k] = true
				f.SyncApply = append(f.SyncApply, k)
			}
		}
	}
	sort.Strings(f.SyncApply)
	return f, err
}

// goBackMethodRefusals are the refusals that only a method makes (13.2): for copy and copyOpen the limits and the plan of the copy, for copyOpen the syncApply databases.
func goBackMethodRefusals(method string, f goBackCopyFacts, s clonesnap.Settings) []api.GoBackNote {
	out := []api.GoBackNote{}
	if method == clonesnap.GoBackSwap {
		return out
	}
	if method == clonesnap.GoBackCopyOpen && len(f.SyncApply) > 0 {
		out = append(out, api.GoBackNote{Code: string(problem.SyncApplyInUse), Detail: "the copy while the database is open is refused when anything uses the strictest write confirmation (remote_apply), because a commit would wait for the standby to replay the copy: " + strings.Join(f.SyncApply, "; ")})
	}
	if n := clonesnap.CheckSnapshotCount(f.Count, s.DatabaseSnapshots.MaxPerDatabase); n != nil {
		out = append(out, api.GoBackNote{Code: n.Code, Detail: n.Detail})
	}
	if n := clonesnap.CheckSnapshotShare(f.Live, f.Held, s.DatabaseSnapshots.MaxBytesPercent); n != nil {
		out = append(out, api.GoBackNote{Code: n.Code, Detail: n.Detail})
	}
	for _, r := range f.Copy.Refusals {
		out = append(out, api.GoBackNote{Code: r.Code, Detail: r.Detail})
	}
	return out
}

// goBackPrimaryChoices are the strategy of each primary instance of the plan of the copy (what the task copies with).
func goBackPrimaryChoices(p clonesnap.Plan) (choices []cloneChoice, servers []string) {
	for _, sv := range p.Servers {
		servers = append(servers, sv.ServerID)
		for _, i := range sv.Instances {
			if i.Role == clonesnap.RolePrimary {
				choices = append(choices, cloneChoice{Group: i.GroupID, Server: sv.ServerID, Instance: int(i.InstanceID), Strategy: i.Strategy, Method: i.Method})
			}
		}
	}
	return choices, servers
}

// DatabaseSnapshotGoBackPlan is getDatabaseSnapshotGoBackPlan: the checks of 13.2, the three methods side by side with what each costs on this cluster now, and what is lost.
func (o *Ops) DatabaseSnapshotGoBackPlan(ctx context.Context, db string, id int64) (api.GoBackPlan, error) {
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return api.GoBackPlan{}, err
	}
	if !s.DatabaseSnapshots.Enabled {
		return api.GoBackPlan{}, problem.New(problem.CloneSnapshotDisabled, "Snapshots of databases are turned off. An administrator turns them on in the settings of clone and snapshot (databaseSnapshots.enabled).")
	}
	row, err := o.goBackRowOf(ctx, db, id)
	if err != nil {
		return api.GoBackPlan{}, err
	}
	names, err := o.databaseNames(ctx)
	if err != nil {
		return api.GoBackPlan{}, err
	}
	if !hasName(names, db) {
		return api.GoBackPlan{}, problem.New(problem.NotFound, "The database does not exist.")
	}
	checks, live, _, err := o.goBackBase(ctx, db, row, nil)
	if err != nil {
		return api.GoBackPlan{}, gbProblem(err)
	}
	f, err := o.goBackCopyFacts(ctx, db, row, s)
	if err != nil {
		return api.GoBackPlan{}, err
	}
	now := time.Now()
	plan := api.GoBackPlan{Snapshot: row.Snap, Checks: checks, Lost: []string{}, LogicalSlots: []string{}, Warnings: []api.GoBackNote{}, Methods: []api.GoBackMethodPlan{}}
	plan.Snapshot.CannotGoBackBecause = []string{}
	if fail := firstFailed(checks); fail != nil {
		plan.Snapshot.CannotGoBackBecause = append(plan.Snapshot.CannotGoBackBecause, fail.Code)
	}
	for _, r := range live {
		plan.WillBeEnded.Sessions += r.Sessions + r.ServiceSessions
		plan.LogicalSlots = append(plan.LogicalSlots, r.LogicalSlots...)
	}
	sort.Strings(plan.LogicalSlots)
	if row.Snap.TakenAt != nil {
		taken := *row.Snap.TakenAt
		plan.TakenAt = &taken
		plan.AgeSeconds = int64(now.Sub(taken) / time.Second)
		plan.Lost = clonesnap.GoBackLost(taken, now)
	}
	plan.KeptAs = api.GoBackPlanKept{Label: clonesnap.KeptStateLabel(row.Snap.Label)}
	for _, w := range f.Copy.Warnings {
		plan.Warnings = append(plan.Warnings, api.GoBackNote{Code: w.Code, Detail: w.Detail})
	}
	var liveBytes int64
	for _, sv := range f.Live.Servers {
		for _, i := range sv.Instances {
			if i.DatabaseBytes > liveBytes {
				liveBytes = i.DatabaseBytes
			}
		}
	}
	copySeconds := f.Copy.Closure.EstimatedSeconds
	for _, m := range clonesnap.GoBackMethods {
		mp := api.GoBackMethodPlan{Method: m, Refusals: goBackMethodRefusals(m, f, s), SnapshotAfter: "kept"}
		facts := clonesnap.GoBackFacts{Snapshot: id, Bytes: row.Snap.TotalBytes, ClosedSeconds: goBackSwapSeconds}
		switch m {
		case clonesnap.GoBackSwap:
			mp.SnapshotAfter = "consumed"
			mp.EstimatedClosedSeconds = goBackSwapSeconds
		case clonesnap.GoBackCopy:
			mp.ExtraSnapshots = 1
			mp.EstimatedCopySeconds = copySeconds
			mp.EstimatedClosedSeconds = copySeconds + goBackSwapSeconds
			mp.ExtraBytesPerServer = liveBytes + maxSnapshotServerBytes(row)
		case clonesnap.GoBackCopyOpen:
			mp.ExtraSnapshots = 1
			mp.EstimatedCopySeconds = copySeconds
			mp.EstimatedClosedSeconds = goBackSwapSeconds
			mp.ExtraBytesPerServer = liveBytes + maxSnapshotServerBytes(row)
		}
		if m == clonesnap.GoBackSwap {
			mp.ExtraBytesPerServer = 0
		}
		facts.ClosedSeconds, facts.CopySeconds = mp.EstimatedClosedSeconds, mp.EstimatedCopySeconds
		facts.At = now.Add(time.Duration(mp.EstimatedCopySeconds+goBackSwapSeconds) * time.Second)
		mp.ClosureAt = now.Add(time.Duration(mp.EstimatedClosedSeconds) * time.Second)
		if m == clonesnap.GoBackCopyOpen {
			mp.ClosureAt = now.Add(time.Duration(mp.EstimatedCopySeconds) * time.Second)
		}
		mp.Text = clonesnap.GoBackText(m, facts)
		mp.Available = len(mp.Refusals) == 0 && firstFailed(checks) == nil
		plan.Methods = append(plan.Methods, mp)
	}
	plan.Snapshot.CanGoBack = goBackPlanCan(plan.Snapshot.CannotGoBackBecause, plan.Methods)
	return plan, nil
}

// goBackPlanCan is the canGoBack of the snapshot inside a plan: no check failed and at least one method is available. The row the plan starts from has
// the zero value (false) and the plan used to leave it, so a plan whose checks all passed said "canGoBack: false" with no reason.
func goBackPlanCan(because []string, methods []api.GoBackMethodPlan) bool {
	if len(because) > 0 {
		return false
	}
	for _, m := range methods {
		if m.Available {
			return true
		}
	}
	return false
}

// maxSnapshotServerBytes is the largest size of the snapshot on one group (what the copy needs on that server).
func maxSnapshotServerBytes(r goBackRow) int64 {
	var m int64
	for _, s := range r.Sizes {
		if s.Bytes > m {
			m = s.Bytes
		}
	}
	return m
}

func hasName(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// RevertDatabaseToSnapshot is revertDatabaseToSnapshot (POST /databases/{name}/snapshots/{id}/go-back): the checks in the order of the answers they give, then the task
// database.snapshot.revert with the method the administrator chose.
func (o *Ops) RevertDatabaseToSnapshot(ctx context.Context, req clonesnap.GoBackRequest, actor string) (task.Task, error) {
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
	if !dbNameRE.MatchString(req.Database) || protectedDB[req.Database] || !hasName(names, req.Database) {
		return task.Task{}, problem.New(problem.NotFound, "The database does not exist.")
	}
	row, err := o.goBackRowOf(ctx, req.Database, req.Snapshot)
	if err != nil {
		return task.Task{}, err
	}
	var bad []problem.FieldError
	if !clonesnap.ValidGoBackMethod(req.Method) {
		bad = append(bad, field("/method", "must be swap, copy or copyOpen: there is no default, the administrator chooses at every going back", "required"))
	}
	if req.Confirm != req.Database {
		bad = append(bad, field("/confirm", "must be the exact name of the database", "invalid"))
	}
	for _, a := range req.Acknowledge {
		if a != clonesnap.AckLogicalSlotsLeft {
			bad = append(bad, field("/acknowledge", "the only acknowledgement is logicalSlotsLeft", "invalid"))
		}
	}
	if len(bad) > 0 {
		return task.Task{}, problem.Validation("The request is invalid.", bad...)
	}
	var allowed bool
	if err := o.asServiceRO(ctx, "postgres", func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce((SELECT r.rolsuper OR (r.rolcreatedb AND pg_catalog.pg_has_role(r.oid, d.datdba, 'USAGE'))
			FROM pg_catalog.pg_roles r, pg_catalog.pg_database d WHERE r.rolname = $1::pg_catalog.text AND d.datname = $2::pg_catalog.text::pg_catalog.name), false)`,
			actor, req.Database).Scan(&allowed)
	}); err != nil {
		return task.Task{}, err
	}
	if !allowed {
		return task.Task{}, problem.New(problem.Forbidden, "The role is not the owner of the database (it must be a superuser, or be able to act as the owner and have CREATEDB).")
	}
	checks, live, topo, err := o.goBackBase(ctx, req.Database, row, req.Acknowledge)
	if err != nil {
		return task.Task{}, gbProblem(err)
	}
	if fail := firstFailed(checks); fail != nil {
		return task.Task{}, problem.New(problem.Code(fail.Code), fail.Detail)
	}
	in := goBackInput{Snapshot: req.Snapshot, Method: req.Method, Actor: actor, Acknowledge: req.Acknowledge, Incoming: row.Physical}
	if req.Method != clonesnap.GoBackSwap {
		f, err := o.goBackCopyFacts(ctx, req.Database, row, s)
		if err != nil {
			return task.Task{}, err
		}
		if refusals := goBackMethodRefusals(req.Method, f, s); len(refusals) > 0 {
			return task.Task{}, problem.New(problem.Code(refusals[0].Code), refusals[0].Detail)
		}
		in.Choices, in.Servers = goBackPrimaryChoices(f.Copy)
		if len(in.Choices) == 0 {
			return task.Task{}, problem.New(problem.Unprocessable, "The plan names no primary instance.")
		}
	}
	if len(in.Servers) == 0 {
		in.Servers = topo.FP.Normalize().Servers
	}
	for _, r := range live {
		if r.Owner != "" {
			in.Owner = r.Owner
			break
		}
	}
	if in.Owner == "" {
		return task.Task{}, problem.New(problem.Unprocessable, "The owner of the database could not be read.")
	}
	nonce, err := newNonce()
	if err != nil {
		return task.Task{}, err
	}
	before, err := o.nextSnapshotID(ctx)
	if err != nil {
		return task.Task{}, err
	}
	in.closureInput = closureInput{Database: req.Database, Nonce: nonce, Reason: clonesnap.ReasonGoBack}
	in.Before = before
	return o.StartTask(ctx, KindDatabaseSnapshotRevert, "database", req.Database, in, actor)
}

// snapshotLabel is the label of a snapshot by id (empty when it has none or is not there).
func (o *Ops) snapshotLabel(ctx context.Context, id int64) string {
	var l string
	_ = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT label FROM kingres_cp.db_snapshot WHERE id = $1`, id).Scan(&l)
	})
	return l
}

// gbProblem makes the error of a closure step the answer of the request: the code and the sentence the task would have been recorded with.
func gbProblem(err error) error {
	var ce *closureError
	if errors.As(err, &ce) {
		return problem.New(ce.code, ce.msg)
	}
	return err
}
