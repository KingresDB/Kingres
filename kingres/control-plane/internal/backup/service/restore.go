// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The operations of the restores (contract 0.49.0): planRestore, startRestore, listRestores, getRestore.

var (
	// ErrPlanStale is 409 plan_stale: the plan that the request confirmed is not what a plan made now would say.
	ErrPlanStale = errors.New("the plan is stale")
	// ErrRestoreInProgress is 409 restore_in_progress.
	ErrRestoreInProgress = errors.New("a restore is under way")
	// ErrNewNameExists is 409 new_name_exists: a restore never overwrites.
	ErrNewNameExists = errors.New("the new name is taken")
)

// ScratchNoRoomError is 409 scratch_no_room.
type ScratchNoRoomError struct{ Text string }

func (e *ScratchNoRoomError) Error() string { return e.Text }

// Live reads the live cluster for the checks of a restore; nil leaves them to the task (which refuses a name that is taken as well).
type Live interface {
	// DatabaseExists says whether a database of this name is in the cluster.
	DatabaseExists(ctx context.Context, name string) (bool, error)
	// TableExists says whether the table is in the database.
	TableExists(ctx context.Context, database, schema, table string) (bool, error)
}

// ServerName is how the plan names the server that makes the scratch restores: the leader's own.
func (s *Service) serverName() string {
	if s.ServerID != "" {
		return s.ServerID
	}
	return "this server"
}

// plan builds the plan of a request on a connection to the system database.
func (s *Service) plan(ctx context.Context, c *pgx.Conn, req restoreplan.Request, now time.Time) (restoreplan.Plan, catalog.Repository, error) {
	var zero catalog.Repository
	if err := req.Validate(); err != nil {
		return restoreplan.Plan{}, zero, err
	}
	chosen, err := s.pickRepository(ctx, c, req.RepositoryID)
	if err != nil {
		return restoreplan.Plan{}, zero, err
	}
	if err := publicKeyRefusal(*chosen, "the planning of a restore"); err != nil {
		return restoreplan.Plan{}, zero, err
	}
	spec, err := jobs.SpecOf(*chosen, s.ClusterID())
	if err != nil {
		return restoreplan.Plan{}, zero, err
	}
	eng := spec.Repository(filepath.Clean(s.DataDir), []string{filepath.Join(s.DataDir, "instances")})
	store, err := s.Engine.OpenStore(eng)
	if err != nil {
		return restoreplan.Plan{}, zero, fmt.Errorf("%w: %s", ErrUnreachable, err.Error())
	}
	lineages, err := catalog.ListLineages(ctx, c)
	if err != nil {
		return restoreplan.Plan{}, zero, err
	}
	// one lineage for each group: the newest one that has a complete backup (an instance that was made again is a new lineage, R5)
	sort.Slice(lineages, func(i, j int) bool { return lineages[i].ID > lineages[j].ID })
	groups := map[int]restoreplan.Group{}
	for _, l := range lineages {
		if l.RepositoryID != chosen.ID {
			continue
		}
		if _, done := groups[l.GroupID]; done {
			continue
		}
		rl := repo.Lineage{GroupID: l.GroupID, SystemIdentifier: l.SystemIdentifier}
		recs, err := s.Engine.List(ctx, engine.Lineage{Repository: eng, GroupID: l.GroupID, SystemIdentifier: l.SystemIdentifier})
		if err != nil {
			return restoreplan.Plan{}, zero, fmt.Errorf("reading the backups of group %d: %w", l.GroupID, err)
		}
		if len(recs) > 0 {
			groups[l.GroupID] = restoreplan.Group{GroupID: l.GroupID, Lineage: rl, Backups: recs}
		}
	}
	in := restoreplan.Inputs{Request: req, Groups: groups, Store: store, Now: now}
	if req.Target.Type == restoreplan.TargetRestorePoint && req.Target.RestorePointID != nil {
		p, err := catalog.GetRestorePoint(ctx, c, *req.Target.RestorePointID)
		if errors.Is(err, catalog.ErrNotFound) {
			return restoreplan.Plan{}, zero, &restoreplan.Refusal{Code: restoreplan.CodeTargetNotAllowed, Text: "the restore point does not exist"}
		}
		if err != nil {
			return restoreplan.Plan{}, zero, err
		}
		pt := restoreplan.Point{ID: p.ID, Name: p.Name, TakenAt: p.TakenAt, State: p.State}
		if len(p.Nodes) > 0 && string(p.Nodes) != "null" {
			if err := json.Unmarshal(p.Nodes, &pt.Nodes); err != nil {
				return restoreplan.Plan{}, zero, fmt.Errorf("the nodes of restore point %d cannot be read: %w", p.ID, err)
			}
		}
		in.Point = &pt
	}
	st, err := catalog.LoadSettings(ctx, c)
	if err != nil {
		return restoreplan.Plan{}, zero, err
	}
	// the major of the servers: the system database is on one of them, and a cluster runs one major
	var major int
	if err := c.QueryRow(ctx, `SELECT current_setting('server_version_num')::int / 10000`).Scan(&major); err == nil {
		in.EngineMajor = major
	}
	if req.Kind == restoreplan.KindCluster {
		if in.Upgrade, err = ReadUpgrade(ctx, c); err != nil {
			return restoreplan.Plan{}, zero, err
		}
	}
	if req.Kind == restoreplan.KindDatabase || req.Kind == restoreplan.KindTable {
		if in.Database, err = s.databaseFacts(ctx, c, req); err != nil {
			return restoreplan.Plan{}, zero, err
		}
	}
	in.ReservePercent = st.Restore.ScratchReservePercent
	in.ReplayMBps = float64(st.Restore.AssumedReplayMegabytesPerSecond)
	in.ReadMBps = planReadRate(*chosen)
	var primaries map[int]string
	if s.Topology != nil {
		if primaries, err = s.Topology.Primaries(ctx); err != nil {
			return restoreplan.Plan{}, zero, fmt.Errorf("reading where the primaries run: %w", err)
		}
		for g := range primaries {
			in.LiveGroups = append(in.LiveGroups, g)
		}
		sort.Ints(in.LiveGroups)
	}
	if req.Kind == restoreplan.KindCluster && in.Point != nil && primaries != nil {
		at := catalog.RestorePoint{ID: in.Point.ID, TakenAt: in.Point.TakenAt}
		if in.Moved, in.Uncertain, in.Members, err = catalog.Placement(ctx, c, at, in.LiveGroups, primaries); err != nil {
			return restoreplan.Plan{}, zero, fmt.Errorf("reading where the primaries ran at the restore point: %w", err)
		}
	}
	over, err := catalog.LoadServerOverrides(ctx, c)
	if err != nil {
		return restoreplan.Plan{}, zero, err
	}
	in.Servers = s.restoreServers(req, groupsOfRequest(req, in), primaries, st, over)
	plan, err := restoreplan.Build(ctx, in)
	return plan, *chosen, err
}

// databaseFacts reads what the registry says of the database of a table or a database restore: whether it is sharded, and for a table of a sharded database whether the table
// is distributed (read in the database itself, when the server can). A database that is not registered gives nil: the planner then decides as it did, and the run refuses.
func (s *Service) databaseFacts(ctx context.Context, c *pgx.Conn, req restoreplan.Request) (*restoreplan.DatabaseFacts, error) {
	var sharded bool
	registered := true
	err := c.QueryRow(ctx, `SELECT sharding_enabled FROM kingres_cp.database_setting WHERE database_name = $1`, req.Database).Scan(&sharded)
	if errors.Is(err, pgx.ErrNoRows) {
		registered = false
	} else if err != nil {
		return nil, fmt.Errorf("reading the settings of the database %s: %w", req.Database, err)
	}
	f := &restoreplan.DatabaseFacts{Sharded: sharded}
	if s.Distributed != nil {
		// the one source of the distributed tables, all of them: a read that fails fails the plan, it is not taken for "none"
		if f.Distributed, err = s.Distributed(ctx, req.Database); err != nil {
			return nil, fmt.Errorf("reading the distributed tables of the database %s: %w", req.Database, err)
		}
	}
	if !registered && len(f.Distributed) == 0 {
		return nil, nil
	}
	return f, nil
}

// groupsOfRequest lists the groups that a request concerns, for the choice of the servers; the planner decides the same way and refuses what does not fit.
func groupsOfRequest(req restoreplan.Request, in restoreplan.Inputs) []int {
	switch {
	case req.Kind == restoreplan.KindInstance && req.GroupID != nil:
		return []int{*req.GroupID}
	case req.Kind == restoreplan.KindCluster && in.Point != nil:
		var out []int
		for _, n := range in.Point.Nodes {
			out = append(out, n.GroupID)
		}
		return out
	case req.GroupID != nil:
		return []int{*req.GroupID}
	}
	var out []int
	for g := range in.Groups {
		out = append(out, g)
	}
	sort.Ints(out)
	if len(out) > 1 {
		return nil
	}
	return out
}

// restoreServers says which servers the restore uses. A scratch restore runs on this server (the leader's, where the scratch place is below the data directory) and its
// free space is read here; an instance or a cluster restore uses the server of each group's primary, whose free space is read by the servers themselves (not yet: -1).
func (s *Service) restoreServers(req restoreplan.Request, groups []int, primaries map[int]string, st settings.Settings, over map[string]settings.ServerOverride) []restoreplan.Server {
	// the scratch memory and the reserve are those of the server, with its own override over the cluster's value
	own := func(id string) (memMB, reserve int) {
		e, err := over[id].Apply(st)
		if err != nil {
			e = st
		}
		return e.Restore.ScratchMemoryMegabytes, e.Restore.ScratchReservePercent
	}
	if req.Kind == restoreplan.KindDatabase || req.Kind == restoreplan.KindTable {
		free := int64(-1)
		if fi, err := repo.StatFS(filepath.Clean(s.DataDir)); err == nil {
			free = int64(fi.FreeBytes) //nolint:gosec // a file system is smaller than 8 EiB
		}
		memMB, reserve := own(s.serverName())
		return []restoreplan.Server{{ID: s.serverName(), FreeBytes: free, MemoryMegabytes: memMB, ReservePercent: reserve, Groups: groups}}
	}
	by := map[string][]int{}
	for _, g := range groups {
		if h, ok := primaries[g]; ok {
			by[h] = append(by[h], g)
		}
	}
	var ids []string
	for h := range by {
		ids = append(ids, h)
	}
	sort.Strings(ids)
	var out []restoreplan.Server
	for _, h := range ids {
		_, reserve := own(h)
		out = append(out, restoreplan.Server{ID: h, FreeBytes: -1, ReservePercent: reserve, Groups: by[h]})
	}
	return out
}

// readRate is the read rate of the last probe in megabytes a second (0 when none was measured): the slowest server that measured one.
func readRate(raw json.RawMessage) float64 {
	var doc struct {
		Servers []struct {
			ReadBytesPerSec float64 `json:"readBytesPerSec"`
		} `json:"servers"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil {
		return 0
	}
	best := 0.0
	for _, s := range doc.Servers {
		if s.ReadBytesPerSec > 0 && (best == 0 || s.ReadBytesPerSec < best) {
			best = s.ReadBytesPerSec
		}
	}
	return roundRate(best / 1e6)
}

// roundRate gives a rate in megabytes a second in whole tenths (three decimals below 1, so a slow repository does not become 0). A probe of a
// small file on a local disk reads from the page cache and gave 1432.4482491828492, a number nobody can read; a rate that is not finite or
// not above 0 counts as not measured.
func roundRate(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	if v < 1 {
		return math.Max(math.Round(v*1000)/1000, 0.001)
	}
	return math.Round(v*10) / 10
}

// PlanRestore answers planRestore: a read, it changes nothing.
func (s *Service) PlanRestore(ctx context.Context, req restoreplan.Request) (restoreplan.Plan, error) {
	var out restoreplan.Plan
	// A plan refuses what the start refuses (issue 70): a name that is taken, a restore that is under way (and the map group, in the planner). The start checks the same, in the same order.
	if err := req.Validate(); err != nil {
		return out, err
	}
	if err := refuseMapGroup(req); err != nil {
		return out, err
	}
	if err := s.checkNameFree(ctx, req); err != nil {
		return out, err
	}
	if err := s.refuseDistributed(ctx, req); err != nil {
		return out, err
	}
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		open, err := catalog.OpenRestores(ctx, c)
		if err != nil {
			return err
		}
		if len(open) > 0 {
			return ErrRestoreInProgress
		}
		out, _, err = s.plan(ctx, c, req, time.Now().UTC())
		return err
	})
	return out, err
}

// RestoreConfirm is the typed confirmation of the restore of an instance or a cluster (design 13.2 and 14): the word, and what the person read in the plan.
type RestoreConfirm struct {
	Word string `json:"word"`
	// GroupID and LastArchivedTime are those of an instance restore: the group, and the time that the plan gives as the end of what survives (RFC 3339, UTC, to the
	// second).
	GroupID          *int   `json:"groupId,omitempty"`
	LastArchivedTime string `json:"lastArchivedTime,omitempty"`
	// ClusterName and RestorePoint are those of a cluster restore.
	ClusterName  string `json:"clusterName,omitempty"`
	RestorePoint string `json:"restorePoint,omitempty"`
	// Upgrade is the id of the unfinished upgrade that the plan names (a cluster restore while an upgrade of the cluster is unfinished).
	Upgrade string `json:"upgrade,omitempty"`
}

// RestoreRequest is the body of startRestore.
type RestoreRequest struct {
	restoreplan.Request
	PlanDigest string          `json:"planDigest"`
	Confirm    *RestoreConfirm `json:"confirm,omitempty"`
	// The acknowledgements of an instance (data loss) and of a cluster (all five); EndTransfers ends the live transfers of phase 24 that a cluster restore finds.
	AcknowledgeDataLoss  bool `json:"acknowledgeDataLoss,omitempty"`
	AcknowledgeDowntime  bool `json:"acknowledgeDowntime,omitempty"`
	AcknowledgeLedger    bool `json:"acknowledgeLedger,omitempty"`
	AcknowledgeSequences bool `json:"acknowledgeSequences,omitempty"`
	AcknowledgeStandbys  bool `json:"acknowledgeStandbys,omitempty"`
	EndTransfers         bool `json:"endTransfers,omitempty"`
	// Admin says that the caller holds kingres_admin; the handler sets it, a body never does. A table or a database is restored for a person who is not an administrator only
	// when the role of the person may read the object now (jobs.MayReadSource).
	Admin bool `json:"-"`
}

// checkClusterConfirm checks the typed confirmation of a cluster restore against the plan: the word, the name of the cluster, the name of the restore point, and the
// five acknowledgements (design 13.2). A cluster whose name this server does not know is checked on the other things only.
func (s *Service) checkClusterConfirm(req RestoreRequest, plan restoreplan.Plan) error {
	c := req.Confirm
	if c == nil || c.Word != "restore" {
		return &ValidationError{"confirm.word", "type the word restore to confirm"}
	}
	if s.ClusterName != nil {
		if want := s.ClusterName(); want != "" && c.ClusterName != want {
			return &ValidationError{"confirm.clusterName", "type the name of the cluster: " + want}
		}
	}
	if plan.Point == nil || c.RestorePoint != *plan.Point {
		return &ValidationError{"confirm.restorePoint", "type the name of the restore point that the plan names"}
	}
	if plan.Upgrade != nil && c.Upgrade != plan.Upgrade.Name {
		return &ValidationError{"confirm.upgrade", "an upgrade of the cluster is unfinished and the restore ends it: type its id, " + plan.Upgrade.Name}
	}
	for field, ok := range map[string]bool{"acknowledgeDataLoss": req.AcknowledgeDataLoss, "acknowledgeDowntime": req.AcknowledgeDowntime, "acknowledgeLedger": req.AcknowledgeLedger,
		"acknowledgeSequences": req.AcknowledgeSequences, "acknowledgeStandbys": req.AcknowledgeStandbys} {
		if !ok {
			return &ValidationError{field, "acknowledge what the plan says: " + field}
		}
	}
	return nil
}

// refuseMapGroup is the refusal of an instance restore of the map group, which the plan and the start both make (issue 70).
func refuseMapGroup(req restoreplan.Request) error {
	if req.Kind == restoreplan.KindInstance && req.GroupID != nil && *req.GroupID == 0 {
		return &restoreplan.Refusal{Code: restoreplan.CodeTargetNotAllowed, Text: "the restore of the map group replaces the system database: it is a part of the restore of a cluster"}
	}
	return nil
}

// checkInstanceConfirm checks what a person typed against the plan the digest names.
func checkInstanceConfirm(req RestoreRequest, plan restoreplan.Plan) error {
	if err := refuseMapGroup(req.Request); err != nil {
		return err
	}
	c := req.Confirm
	if c == nil || c.Word != "restore" {
		return &ValidationError{"confirm.word", "type the word restore to confirm"}
	}
	if req.GroupID == nil || c.GroupID == nil || *c.GroupID != *req.GroupID {
		return &ValidationError{"confirm.groupId", "type the number of the group that is restored"}
	}
	if len(plan.Groups) != 1 {
		return &ValidationError{"planDigest", "the plan of an instance restore names one group"}
	}
	g := plan.Groups[0]
	want := g.LastArchivedSegment
	if !g.LastArchivedAt.IsZero() {
		want = g.LastArchivedAt.UTC().Format(time.RFC3339)
	}
	if c.LastArchivedTime != want {
		return &ValidationError{"confirm.lastArchivedTime", "type the time that the plan gives as the end of what survives: " + want}
	}
	if !req.AcknowledgeDataLoss {
		return &ValidationError{"acknowledgeDataLoss", "acknowledge that the data after the last archived segment of the group is lost, and that a distributed transaction that touched this group and another may now be partly there"}
	}
	return nil
}

// StartRestore starts the restore of a table or a database from a plan that was confirmed with its digest. The role is the database role of the person who asked; the
// load runs as it.
func (s *Service) StartRestore(ctx context.Context, req RestoreRequest, actor string) (task.Task, int64, error) {
	if err := s.needTasks(); err != nil {
		return task.Task{}, 0, err
	}
	if req.PlanDigest == "" {
		return task.Task{}, 0, &ValidationError{"planDigest", "a restore starts from a plan: ask for the plan first and send its digest"}
	}
	if err := req.Validate(); err != nil {
		return task.Task{}, 0, err
	}
	if req.Kind == restoreplan.KindInstance && req.GroupID == nil {
		return task.Task{}, 0, &ValidationError{"groupId", "the restore of an instance names its group"}
	}
	// a name that is taken is refused before anything is recorded
	if err := s.checkNameFree(ctx, req.Request); err != nil {
		return task.Task{}, 0, err
	}
	if err := s.refuseDistributed(ctx, req.Request); err != nil {
		return task.Task{}, 0, err
	}
	var plan restoreplan.Plan
	var rep catalog.Repository
	var row catalog.Restore
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		var err error
		if plan, rep, err = s.plan(ctx, c, req.Request, time.Now().UTC()); err != nil {
			return err
		}
		if plan.Digest != req.PlanDigest {
			return ErrPlanStale
		}
		if len(plan.Refusals) > 0 {
			return &ScratchNoRoomError{Text: plan.Refusals[0].Text}
		}
		if req.Kind == restoreplan.KindInstance {
			if err := checkInstanceConfirm(req, plan); err != nil {
				return err
			}
		}
		if req.Kind == restoreplan.KindCluster {
			if err := s.checkClusterConfirm(req, plan); err != nil {
				return err
			}
		}
		open, err := catalog.OpenRestores(ctx, c)
		if err != nil {
			return err
		}
		if len(open) > 0 {
			return ErrRestoreInProgress
		}
		row, err = catalog.CreateRestore(ctx, c, req.Kind, req.Request, plan, plan.Digest, actor)
		return err
	})
	if err != nil {
		return task.Task{}, 0, err
	}
	kind := jobs.KindRestoreTable
	var input any = jobs.RestoreInput{RestoreID: row.ID, RepositoryID: rep.ID, Plan: plan, Role: actor, Admin: req.Admin}
	switch req.Kind {
	case restoreplan.KindDatabase:
		kind = jobs.KindRestoreDatabase
	case restoreplan.KindInstance:
		kind = jobs.KindRestoreInstance
		input = jobs.RestoreInstanceInput{RestoreID: row.ID, RepositoryID: rep.ID, GroupID: *req.GroupID, Plan: plan, Role: actor}
	case restoreplan.KindCluster:
		kind = jobs.KindRestoreCluster
		input = jobs.RestoreClusterInput{RestoreID: row.ID, RepositoryID: rep.ID, Plan: plan, Role: actor}
	}
	t, err := s.Tasks.Start(ctx, kind, jobs.SubjectRestoreType, jobs.SubjectRestoreID, input, actor)
	if err != nil {
		s.dropRestoreRow(ctx, row.ID, err)
		return task.Task{}, 0, err
	}
	_ = s.Sys(ctx, func(c *pgx.Conn) error { return catalog.SetRestoreTask(ctx, c, row.ID, t.ID) })
	return t, row.ID, nil
}

// dropRestoreRow records that a restore never started.
func (s *Service) dropRestoreRow(ctx context.Context, id int64, why error) {
	_ = s.Sys(context.WithoutCancel(ctx), func(c *pgx.Conn) error {
		return catalog.FinishRestore(ctx, c, id, "failed", map[string]any{"error": "the restore did not start: " + why.Error()})
	})
}

// checkNameFree refuses a new name that is taken, when the live cluster can be asked.
func (s *Service) checkNameFree(ctx context.Context, req restoreplan.Request) error {
	if s.Live == nil {
		return nil
	}
	switch req.Kind {
	case restoreplan.KindDatabase:
		ok, err := s.Live.DatabaseExists(ctx, req.NewName)
		if err != nil {
			return err
		}
		if ok {
			return fmt.Errorf("%w: database %s", ErrNewNameExists, req.NewName)
		}
	case restoreplan.KindTable:
		sch, tab, _ := restoreplan.SplitName(req.NewName)
		ok, err := s.Live.TableExists(ctx, req.Database, sch, tab)
		if err != nil {
			return err
		}
		if ok {
			return fmt.Errorf("%w: table %s.%s", ErrNewNameExists, sch, tab)
		}
	}
	return nil
}

// refuseDistributed is the refusal of a table or a database restore of a distributed table, which the plan and the start both make: such a restore loads rows into a new
// ordinary name, and the run stops with "only an ordinary table can be restored" at the first distributed table, after a plan that said yes. It judges by what the database
// has now; the run reads the table as it was at the point. It reads the same list as the plan (Service.Distributed), and the texts are the plan's (restoreplan.ShardedDatabaseRefusal,
// DistributedTableRefusal). A read that fails is an error, not "no distributed table"; only a server that has no reader (Distributed is nil) refuses nothing here.
func (s *Service) refuseDistributed(ctx context.Context, req restoreplan.Request) error {
	if s.Distributed == nil || (req.Kind != restoreplan.KindDatabase && req.Kind != restoreplan.KindTable) {
		return nil
	}
	names, err := s.Distributed(ctx, req.Database)
	if err != nil {
		return fmt.Errorf("reading the distributed tables of the database %s: %w", req.Database, err)
	}
	if len(names) == 0 {
		return nil
	}
	if req.Kind == restoreplan.KindDatabase {
		return &restoreplan.Refusal{Code: restoreplan.CodeTargetNotAllowed, Text: restoreplan.ShardedDatabaseRefusal(req.Database, names)}
	}
	if (&restoreplan.DatabaseFacts{Distributed: names}).IsDistributed(req.Table) {
		return &restoreplan.Refusal{Code: restoreplan.CodeTargetNotAllowed, Text: restoreplan.DistributedTableRefusal(req.Table)}
	}
	return nil
}

func restoreJSON(r catalog.Restore) map[string]any {
	raw := func(b json.RawMessage) any {
		if len(b) == 0 || string(b) == "null" {
			return nil
		}
		return b
	}
	return map[string]any{"id": r.ID, "taskId": r.TaskID, "kind": r.Kind, "target": raw(r.Target), "plan": raw(r.Plan), "state": r.State, "startedAt": r.StartedAt,
		"finishedAt": r.FinishedAt, "report": raw(r.Result), "createdAt": r.CreatedAt, "requestedBy": r.Actor}
}

// Restores lists the restores, newest first.
func (s *Service) Restores(ctx context.Context, limit int, cursor string) (Page[map[string]any], error) {
	var all []map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		rows, err := catalog.ListRestores(ctx, c)
		for _, r := range rows {
			all = append(all, restoreJSON(r))
		}
		return err
	})
	if err != nil {
		return Page[map[string]any]{}, err
	}
	return page(all, limit, cursor)
}

// Restore reads one restore.
func (s *Service) Restore(ctx context.Context, id int64) (map[string]any, error) {
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		r, err := catalog.GetRestore(ctx, c, id)
		if errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		}
		out = restoreJSON(r)
		return err
	})
	return out, err
}

// planReadRate is the read rate that the estimate of a restore uses: the rate of the probe of the repository, except for a repository of the kind
// directory. The probe reads a small file of a directory from the page cache of the machine (1326 MB/s was shown as a "measured download"), a
// figure that says nothing about reading a whole backup, and a directory has no download. Its rate counts as not measured, so the plan adds no
// download time and shows no download rate.
func planReadRate(r catalog.Repository) float64 {
	if r.Kind == "directory" {
		return 0
	}
	return readRate(r.LastProbe)
}
