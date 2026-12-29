// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

const restoreSeg = 16 << 20

type recordingStarter struct {
	kind     string
	input    jobs.RestoreInput
	instance jobs.RestoreInstanceInput
	cluster  jobs.RestoreClusterInput
	calls    int
}

func (r *recordingStarter) Start(_ context.Context, kind, _, _ string, input any, _ string) (task.Task, error) {
	r.calls++
	r.kind = kind
	switch in := input.(type) {
	case jobs.RestoreInput:
		r.input = in
	case jobs.RestoreInstanceInput:
		r.instance = in
	case jobs.RestoreClusterInput:
		r.cluster = in
	}
	return task.Task{ID: 77, Kind: kind}, nil
}

type oneGroup struct{ g int }

func (oneGroup) Servers(context.Context) ([]string, error) { return []string{"a"}, nil }
func (o oneGroup) Primaries(context.Context) (map[int]string, error) {
	return map[int]string{o.g: "a"}, nil
}

type liveNames struct{ db, table map[string]bool }

func (l liveNames) DatabaseExists(_ context.Context, n string) (bool, error) { return l.db[n], nil }
func (l liveNames) TableExists(_ context.Context, db, s, t string) (bool, error) {
	return l.table[db+"."+s+"."+t], nil
}

// restoreRig makes a repository with one lineage, a full backup that ends in segment 6, WAL from 1 to 12 and a restore point in segment 9, as records and empty objects (the
// planner reads names and records, never the contents).
func restoreRig(t *testing.T, backupSize int64) (*service.Service, *recordingStarter, int64, string, func(seg int)) {
	t.Helper()
	return restoreRigGroup(t, backupSize, 0)
}

func restoreRigGroup(t *testing.T, backupSize int64, group int) (*service.Service, *recordingStarter, int64, string, func(seg int)) {
	t.Helper()
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dataDir, "repo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	made, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "r", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true}, "t")
	if err != nil {
		t.Fatal(err)
	}
	repoID := made["id"].(int64)
	if err := catalog.RecordProbe(ctx, sys, repoID, true, "ok", map[string]any{"servers": []map[string]any{{"readBytesPerSec": 50e6}}}); err != nil {
		t.Fatal(err)
	}
	row, _ := catalog.GetRepository(ctx, sys, repoID)
	spec, _ := jobs.SpecOf(row, "cluster-test")
	lr := spec.Repository(dataDir, []string{filepath.Join(dataDir, "instances")})
	st, err := s.Engine.OpenStore(lr)
	if err != nil {
		t.Fatal(err)
	}
	lin := repo.Lineage{GroupID: group, SystemIdentifier: "42"}
	cat, err := catalog.EnsureLineage(ctx, sys, repoID, lin, "t")
	if err != nil {
		t.Fatal(err)
	}
	// the backup is of the major that the servers run: the plan refuses another (engine_major_mismatch)
	var major int
	if err := sys.QueryRow(ctx, `SELECT current_setting('server_version_num')::int / 10000`).Scan(&major); err != nil {
		t.Fatal(err)
	}
	rec := repo.BackupRecord{Lineage: lin, Label: repo.NewLabel(time.Now().Add(-5*time.Hour), false), Kind: repo.KindFull, PGMajor: major, Timeline: 1, WALSegmentSize: restoreSeg, Files: 1,
		SizeBytes: backupSize, StoredBytes: backupSize / 2, StartLSN: repo.FormatLSN(5*restoreSeg + 100), EndLSN: repo.FormatLSN(6*restoreSeg + 200), FinishedAt: time.Now().Add(-5 * time.Hour),
		WALRanges: []repo.WALRange{{Timeline: 1, StartLSN: repo.FormatLSN(5*restoreSeg + 100), EndLSN: repo.FormatLSN(6*restoreSeg + 200)}}}
	if _, err := st.Put(ctx, repo.BackupDataKey(lin, rec.Label, "backup_manifest"), strings.NewReader("m"), repo.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := repo.WriteBackupComplete(ctx, st, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.UpsertBackup(ctx, sys, cat.ID, nil, rec, "t"); err != nil {
		t.Fatal(err)
	}
	put := func(n int) {
		w, _ := repo.ParseWALName(repo.SegmentName(1, uint64(n)*restoreSeg, restoreSeg))
		if _, err := st.Put(ctx, repo.ArchiveKey(lin, w, ".gz"), strings.NewReader("w"), repo.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for n := 1; n <= 12; n++ {
		put(n)
	}
	nodes, _ := json.Marshal([]map[string]any{{"nodeId": 1, "groupId": group, "restoreLsn": repo.FormatLSN(9*restoreSeg + 500), "timeline": 1, "walArrived": true}})
	if _, err := catalog.UpsertRestorePoint(ctx, sys, catalog.RestorePoint{Name: "rp-1", TakenAt: time.Now().Add(-2 * time.Hour), Trigger: "manual", Nodes: nodes, State: "taken", RepositoryID: &repoID}, "t"); err != nil {
		t.Fatal(err)
	}
	rs := &recordingStarter{}
	s.Tasks, s.Topology, s.ServerID = rs, oneGroup{g: group}, "a"
	// drop removes one WAL segment from the archive, so that the range has a hole
	drop := func(n int) {
		w, _ := repo.ParseWALName(repo.SegmentName(1, uint64(n)*restoreSeg, restoreSeg))
		if err := st.Delete(ctx, repo.ArchiveKey(lin, w, ".gz")); err != nil {
			t.Fatal(err)
		}
	}
	return s, rs, repoID, rec.Label, drop
}

func tableRequest(pointID int64) restoreplan.Request {
	return restoreplan.Request{Kind: restoreplan.KindTable, Target: restoreplan.Target{Type: restoreplan.TargetRestorePoint, RestorePointID: &pointID}, Database: "shop", Table: "public.orders", NewName: "orders_old"}
}

// The plan is made from the catalogue and the repository, starts the right task from a confirmed digest, and refuses a stale plan, a second restore, a taken name and a
// server that has no room.
func TestPlanAndStartOfATableRestoreOnTheSystemDatabase(t *testing.T) {
	s, rs, _, label, drop := restoreRig(t, 1<<30)
	ctx := context.Background()
	pts, err := s.RestorePoints(ctx, 10, "")
	if err != nil || len(pts.Items) != 1 {
		t.Fatalf("%+v %v", pts, err)
	}
	pid := pts.Items[0]["id"].(int64)

	plan, err := s.PlanRestore(ctx, tableRequest(pid))
	if err != nil {
		t.Fatal(err)
	}
	g := plan.Groups[0]
	if len(g.Backups) != 1 || g.Backups[0] != label || !g.ArchiveComplete || g.WALRange.Count != 5 || g.Target.Kind != "name" || g.Target.Value != "rp-1" || plan.Digest == "" {
		t.Fatalf("the plan: %+v", plan)
	}
	// The repository is a directory: the rate of its probe (50 MB/s here) is a read of the page cache, so the plan shows no download rate and the estimate is the replay alone
	// (TestPlanReadRateIgnoresTheProbeOfADirectory has the other kinds).
	replayOnly := int64(float64(g.EstimateInputs.WALBytes)/(g.EstimateInputs.ReplayMegabytesPerSecond*1e6)) + 1
	if g.EstimateInputs.DownloadMeasured || g.EstimateInputs.DownloadMegabytesPerSecond != 0 || g.EstimatedSeconds != replayOnly {
		t.Errorf("the estimate of a directory repository counts a download: %d s, %+v", g.EstimatedSeconds, g.EstimateInputs)
	}
	if len(plan.Servers) != 1 || plan.Servers[0].ServerID != "a" || plan.Servers[0].DiskFreeBytes <= 0 {
		t.Errorf("the servers: %+v", plan.Servers)
	}

	// a cluster goes only to a restore point, and a restore point that is not there is not a target
	if _, err := s.PlanRestore(ctx, restoreplan.Request{Kind: restoreplan.KindCluster, Target: restoreplan.Target{Type: restoreplan.TargetLatest}}); !isRefusal(err, restoreplan.CodeTargetNotAllowed) {
		t.Errorf("a cluster to latest: %v", err)
	}
	if _, err := s.PlanRestore(ctx, tableRequest(9999)); !isRefusal(err, restoreplan.CodeTargetNotAllowed) {
		t.Errorf("a restore point that is not there: %v", err)
	}

	// the start needs the digest of the plan that was read
	req := service.RestoreRequest{Request: tableRequest(pid)}
	var ve *service.ValidationError
	if _, _, err := s.StartRestore(ctx, req, "alice"); !errors.As(err, &ve) {
		t.Fatalf("a start without a digest: %v", err)
	}
	req.PlanDigest = "not-the-digest"
	if _, _, err := s.StartRestore(ctx, req, "alice"); !errors.Is(err, service.ErrPlanStale) || rs.calls != 0 {
		t.Fatalf("a plan that is not the plan of now: %v (%d tasks)", err, rs.calls)
	}

	// a taken name
	s.Live = liveNames{table: map[string]bool{"shop.public.orders_old": true}}
	req.PlanDigest = plan.Digest
	if _, _, err := s.StartRestore(ctx, req, "alice"); !errors.Is(err, service.ErrNewNameExists) || rs.calls != 0 {
		t.Fatalf("a taken name: %v (%d tasks)", err, rs.calls)
	}
	s.Live = liveNames{}

	tk, id, err := s.StartRestore(ctx, req, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if tk.ID != 77 || rs.kind != jobs.KindRestoreTable || rs.input.RestoreID != id || rs.input.Role != "alice" || rs.input.Plan.Digest != plan.Digest {
		t.Fatalf("the task that was started: %s %+v", rs.kind, rs.input)
	}
	row, err := s.Restore(ctx, id)
	if err != nil || row["state"] != "planned" || row["taskId"] == nil {
		t.Fatalf("the restore row: %v %v", row, err)
	}
	// one restore at a time
	if _, _, err := s.StartRestore(ctx, req, "alice"); !errors.Is(err, service.ErrRestoreInProgress) {
		t.Fatalf("a second restore: %v", err)
	}
	page, err := s.Restores(ctx, 10, "")
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("%+v %v", page, err)
	}

	// the restore has ended: a plan is refused while one is under way (before the archive is looked at)
	if err := s.Sys(ctx, func(c *pgx.Conn) error { return catalog.FinishRestore(ctx, c, id, "failed", nil) }); err != nil {
		t.Fatal(err)
	}
	// a hole in the archive after the plan was read: the plan is refused
	drop(8)
	if _, err := s.PlanRestore(ctx, tableRequest(pid)); !isRefusal(err, restoreplan.CodeArchiveGap) || !strings.Contains(err.Error(), repo.SegmentName(1, 8*restoreSeg, restoreSeg)) {
		t.Fatalf("a hole in the archive: %v", err)
	}
}

func isRefusal(err error, code string) bool {
	var r *restoreplan.Refusal
	return errors.As(err, &r) && r.Code == code
}

// A server that has not the disk for the restore and the reserve is refused at the start with the sizes, and nothing is started or recorded as running.
func TestARestoreThatNeedsMoreDiskThanTheServerHasIsRefused(t *testing.T) {
	s, rs, _, _, _ := restoreRig(t, 1<<60)
	ctx := context.Background()
	pts, _ := s.RestorePoints(ctx, 10, "")
	pid := pts.Items[0]["id"].(int64)
	plan, err := s.PlanRestore(ctx, tableRequest(pid))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Refusals) != 1 || plan.Refusals[0].Code != restoreplan.CodeScratchNoRoom {
		t.Fatalf("refusals: %+v", plan.Refusals)
	}
	var nr *service.ScratchNoRoomError
	if _, _, err := s.StartRestore(ctx, service.RestoreRequest{Request: tableRequest(pid), PlanDigest: plan.Digest}, "alice"); !errors.As(err, &nr) || rs.calls != 0 {
		t.Fatalf("%v (%d tasks)", err, rs.calls)
	}
	// nothing is left open: a restore that did not start must not block the next one
	open := 0
	_ = s.Sys(ctx, func(c *pgx.Conn) error {
		o, err := catalog.OpenRestores(ctx, c)
		open = len(o)
		return err
	})
	if open != 0 {
		t.Errorf("%d restores are open", open)
	}
	_ = fmt.Sprint(engine.TargetLatest)
}

func instanceRequest(group int) restoreplan.Request {
	return restoreplan.Request{Kind: restoreplan.KindInstance, Target: restoreplan.Target{Type: restoreplan.TargetLatest}, GroupID: &group}
}

// The restore of an instance starts only from a plan that the person confirmed by typing what the plan says: the word, the group, the time that the archive ends at, and the
// acknowledgement; the map group is never restored alone.
func TestStartOfAnInstanceRestoreNeedsTheTypedConfirmation(t *testing.T) {
	s, rs, _, _, _ := restoreRigGroup(t, 1<<30, 1)
	ctx := context.Background()
	plan, err := s.PlanRestore(ctx, instanceRequest(1))
	if err != nil {
		t.Fatal(err)
	}
	g := plan.Groups[0]
	if g.LastArchivedSegment == "" || g.LastArchivedAt.IsZero() {
		t.Fatalf("the plan does not say where the archive ends: %+v", g)
	}
	good := func() service.RestoreRequest {
		one := 1
		return service.RestoreRequest{Request: instanceRequest(1), PlanDigest: plan.Digest, AcknowledgeDataLoss: true,
			Confirm: &service.RestoreConfirm{Word: "restore", GroupID: &one, LastArchivedTime: g.LastArchivedAt.UTC().Format(time.RFC3339)}}
	}
	var ve *service.ValidationError
	for name, mod := range map[string]func(r *service.RestoreRequest){
		"no confirmation":    func(r *service.RestoreRequest) { r.Confirm = nil },
		"another word":       func(r *service.RestoreRequest) { r.Confirm.Word = "yes" },
		"another group":      func(r *service.RestoreRequest) { two := 2; r.Confirm.GroupID = &two },
		"another time":       func(r *service.RestoreRequest) { r.Confirm.LastArchivedTime = "2020-01-01T00:00:00Z" },
		"no acknowledgement": func(r *service.RestoreRequest) { r.AcknowledgeDataLoss = false },
	} {
		r := good()
		mod(&r)
		if _, _, err := s.StartRestore(ctx, r, "alice"); !errors.As(err, &ve) || rs.calls != 0 {
			t.Errorf("%s: %v (%d tasks)", name, err, rs.calls)
		}
	}
	tk, id, err := s.StartRestore(ctx, good(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if tk.ID != 77 || rs.kind != jobs.KindRestoreInstance || rs.instance.RestoreID != id || rs.instance.GroupID != 1 || rs.instance.Plan.Digest != plan.Digest {
		t.Fatalf("the task that was started: %s %+v", rs.kind, rs.instance)
	}
}

func TestTheMapGroupIsNotRestoredAlone(t *testing.T) {
	s, rs, _, _, _ := restoreRig(t, 1<<30)
	ctx := context.Background()
	// the plan refuses the map group (issue 70), so no digest of a plan of it exists: the start refuses whatever digest and words it is given, and starts no task
	if _, err := s.PlanRestore(ctx, instanceRequest(0)); !isRefusal(err, restoreplan.CodeTargetNotAllowed) {
		t.Fatalf("the plan of the map group: %v", err)
	}
	zero := 0
	req := service.RestoreRequest{Request: instanceRequest(0), PlanDigest: "0000", AcknowledgeDataLoss: true,
		Confirm: &service.RestoreConfirm{Word: "restore", GroupID: &zero, LastArchivedTime: time.Now().UTC().Format(time.RFC3339)}}
	if _, _, err := s.StartRestore(ctx, req, "alice"); err == nil || rs.calls != 0 {
		t.Fatalf("the map group: %v (%d tasks)", err, rs.calls)
	}
}

// The restore of a cluster starts only from a plan to a restore point and the typed words: the word, the name of the cluster, the name of the point, and the five
// acknowledgements.
func TestStartOfAClusterRestoreNeedsTheTypedConfirmation(t *testing.T) {
	s, rs, _, _, _ := restoreRig(t, 1<<30)
	s.ClusterName = func() string { return "prod" }
	ctx := context.Background()
	pts, err := s.RestorePoints(ctx, 10, "")
	if err != nil || len(pts.Items) != 1 {
		t.Fatalf("%+v %v", pts, err)
	}
	pid := pts.Items[0]["id"].(int64)
	creq := restoreplan.Request{Kind: restoreplan.KindCluster, Target: restoreplan.Target{Type: restoreplan.TargetRestorePoint, RestorePointID: &pid}}
	plan, err := s.PlanRestore(ctx, creq)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Point == nil || plan.Groups[0].RestoreLSN == "" {
		t.Fatalf("the plan does not carry the LSN of the point that the replay must reach: %+v", plan.Groups)
	}
	good := func() service.RestoreRequest {
		return service.RestoreRequest{Request: creq, PlanDigest: plan.Digest, Confirm: &service.RestoreConfirm{Word: "restore", ClusterName: "prod", RestorePoint: *plan.Point},
			AcknowledgeDataLoss: true, AcknowledgeDowntime: true, AcknowledgeLedger: true, AcknowledgeSequences: true, AcknowledgeStandbys: true}
	}
	var ve *service.ValidationError
	for name, mod := range map[string]func(r *service.RestoreRequest){
		"no confirmation": func(r *service.RestoreRequest) { r.Confirm = nil },
		"another word":    func(r *service.RestoreRequest) { r.Confirm.Word = "yes" },
		"another cluster": func(r *service.RestoreRequest) { r.Confirm.ClusterName = "test" },
		"another point":   func(r *service.RestoreRequest) { r.Confirm.RestorePoint = "rp-9" },
		"no data loss":    func(r *service.RestoreRequest) { r.AcknowledgeDataLoss = false },
		"no downtime":     func(r *service.RestoreRequest) { r.AcknowledgeDowntime = false },
		"no ledger":       func(r *service.RestoreRequest) { r.AcknowledgeLedger = false },
		"no sequences":    func(r *service.RestoreRequest) { r.AcknowledgeSequences = false },
		"no standbys":     func(r *service.RestoreRequest) { r.AcknowledgeStandbys = false },
	} {
		r := good()
		mod(&r)
		if _, _, err := s.StartRestore(ctx, r, "alice"); !errors.As(err, &ve) || rs.calls != 0 {
			t.Errorf("%s: %v (%d tasks)", name, err, rs.calls)
		}
	}
	tk, id, err := s.StartRestore(ctx, good(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if tk.ID != 77 || rs.kind != jobs.KindRestoreCluster || rs.cluster.RestoreID != id || rs.cluster.Plan.Digest != plan.Digest {
		t.Fatalf("the task that was started: %s %+v", rs.kind, rs.cluster)
	}
}
