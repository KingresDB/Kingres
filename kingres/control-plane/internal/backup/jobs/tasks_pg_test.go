// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// fakeTopology is a cluster of two servers: group 0 runs on a, group 1 on b.
type fakeTopology struct{ primaries map[int]string }

func (f fakeTopology) Servers(context.Context) ([]string, error) { return []string{"a", "b"}, nil }
func (f fakeTopology) Primaries(context.Context) (map[int]string, error) {
	return f.primaries, nil
}

// rig is a leader (server a) and a second server (b) over the system database of a real PostgreSQL instance. The two workers use the engine they are given, and the
// call from a to b goes through the JSON of the internal API, with the strict decoding of the body that the server does.
type rig struct {
	t       *testing.T
	sys     *pgx.Conn
	dataDir string
	spec    RepoSpec
	repoID  int64
	workers map[string]*Worker
	tasks   *Tasks
	eng     *task.Engine
	starter *Starter
	// down makes the call to a server fail as if its connection broke.
	down map[string]bool
}

func newRig(t *testing.T, engA, engB, leaderEng engine.Engine, primaries map[int]string) *rig {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, sys: sys, dataDir: filepath.Join(in.Root, "kingresd"), workers: map[string]*Worker{}, down: map[string]bool{}}
	if err := os.MkdirAll(r.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.dataDir, "repo")
	cfg, _ := json.Marshal(map[string]any{"directory": dir, "base": r.dataDir, "acknowledgePlainDirectory": true})
	row, err := catalog.CreateRepository(ctx, sys, "main", "directory", cfg, nil, "c1", "t")
	if err != nil {
		t.Fatal(err)
	}
	r.repoID = row.ID
	if r.spec, err = SpecOf(row, "c1"); err != nil {
		t.Fatal(err)
	}
	groupsOf := func(server string) map[int]string {
		out := map[int]string{}
		for g, s := range primaries {
			if s == server {
				out[g] = fmt.Sprintf("70%02d", g)
			}
		}
		return out
	}
	r.workers["a"] = &Worker{Self: "a", Engine: engA, Instances: fakeInstances{groupsOf("a")}, DataDir: r.dataDir}
	r.workers["b"] = &Worker{Self: "b", Engine: engB, Instances: fakeInstances{groupsOf("b")}, DataDir: r.dataDir}
	call := func(ctx context.Context, server, method, path string, in, out any) error {
		if r.down[server] {
			return errors.New("the connection to " + server + " broke")
		}
		body, _ := json.Marshal(in)
		res, err := r.workers[server].HandleCall(ctx, method+" "+path, body)
		if err != nil {
			return err
		}
		b, _ := json.Marshal(res)
		return json.Unmarshal(b, out)
	}
	disp := &Dispatcher{Self: "a", Worker: r.workers["a"], Call: call, Topology: fakeTopology{primaries}}
	r.tasks = &Tasks{Sys: func(ctx context.Context, f func(c *pgx.Conn) error) error {
		c, err := pgx.Connect(ctx, in.DSN(sysdb.Database))
		if err != nil {
			return err
		}
		defer c.Close(context.WithoutCancel(ctx))
		return f(c)
	}, Peers: disp, Engine: leaderEng, ClusterID: func() string { return "c1" }, DataDir: r.dataDir, PollEvery: 20 * time.Millisecond}
	r.eng, err = task.NewEngine(task.NewMemStore(), r.tasks.Definitions(), task.Options{Holder: "leader"})
	if err != nil {
		t.Fatal(err)
	}
	r.starter = &Starter{Engine: func() *task.Engine { return r.eng }}
	return r
}

// run starts a task and waits for its end.
func (r *rig) run(kind, subjType, subjID string, input any) task.Task {
	r.t.Helper()
	tk, err := r.starter.Start(context.Background(), kind, subjType, subjID, input, "tester")
	if err != nil {
		r.t.Fatalf("starting %s: %v", kind, err)
	}
	r.starter.Wait()
	got, err := r.eng.Get(context.Background(), tk.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r *rig) repository() catalog.Repository {
	r.t.Helper()
	row, err := catalog.GetRepository(context.Background(), r.sys, r.repoID)
	if err != nil {
		r.t.Fatal(err)
	}
	return row
}

func (r *rig) backups() []catalog.Backup {
	r.t.Helper()
	b, err := catalog.ListAllBackups(context.Background(), r.sys, catalog.BackupFilter{})
	if err != nil {
		r.t.Fatal(err)
	}
	return b
}

func steppingClock() func() time.Time {
	t := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return func() time.Time { t = t.Add(time.Minute); return t }
}

func initFake(t *testing.T, r *rig, f *engine.Fake) {
	t.Helper()
	if err := f.RepositoryInit(context.Background(), r.workers["a"].repository(r.spec), engine.Identity{ClusterID: "c1"}); err != nil {
		t.Fatal(err)
	}
}

// The repository is ready only when every server reached it (design 8.2, R10): one server that fails a step, or that cannot be asked, makes it unreachable and names
// the server and the step; a later probe that succeeds everywhere makes it ready again.
func TestTheProbeMakesARepositoryReadyOnlyWhenEveryServerReachedIt(t *testing.T) {
	fakeA, fakeB := engine.NewFake(), engine.NewFake()
	r := newRig(t, fakeA, fakeB, fakeA, map[int]string{0: "a", 1: "b"})
	initFake(t, r, fakeA)
	initFake(t, r, fakeB)
	in := ProbeInput{RepositoryID: r.repoID}

	tk := r.run(KindProbe, SubjectProbe, "1", in)
	row := r.repository()
	if tk.State != task.Done || row.State != "ready" || row.LastProbeAt == nil {
		t.Fatalf("%s %+v %s / %+v", tk.State, tk.Error, row.State, row)
	}
	var doc struct {
		OK      bool
		Servers []struct{ Server string }
	}
	if err := json.Unmarshal(row.LastProbe, &doc); err != nil || !doc.OK || len(doc.Servers) != 2 || doc.Servers[0].Server != "a" || doc.Servers[1].Server != "b" {
		t.Fatalf("%s %v", row.LastProbe, err)
	}

	// a server whose probe fails a step: unreachable, and the state says which server and which step
	fakeB.FailOn["RepositoryProbe"] = errors.New("the mount is gone")
	r.run(KindProbe, SubjectProbe, "1", in)
	row = r.repository()
	if row.State != "unreachable" || !strings.Contains(row.StateDetail, "b: ") {
		t.Fatalf("one server failed and the repository is %s (%q)", row.State, row.StateDetail)
	}

	// a server that cannot be asked has not shown that it can use the repository
	r.down["b"] = true
	r.run(KindProbe, SubjectProbe, "1", in)
	row = r.repository()
	if row.State != "unreachable" || !strings.Contains(row.StateDetail, "reach the server") || !strings.Contains(row.StateDetail, "b: ") {
		t.Fatalf("%s (%q)", row.State, row.StateDetail)
	}

	r.down["b"] = false
	r.run(KindProbe, SubjectProbe, "1", in)
	if row = r.repository(); row.State != "ready" {
		t.Fatalf("%s (%q)", row.State, row.StateDetail)
	}
	// a repository that does not exist ends the task
	if tk := r.run(KindProbe, SubjectProbe, "9", ProbeInput{RepositoryID: 9}); tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "not_found" {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
}

func backupsOf(bs []catalog.Backup, kind string) (n int) {
	for _, b := range bs {
		if b.Kind == kind {
			n++
		}
	}
	return n
}

// A run backs up each group on the server that runs its primary, one after the other, and records the backups, the lineages and the outcome of every group.
func TestARunBacksUpEveryGroupWhereItsPrimaryRuns(t *testing.T) {
	fake := engine.NewFake()
	fake.Clock = steppingClock()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a", 1: "b"})
	initFake(t, r, fake)
	run := func(kind string, fallback bool) task.Task {
		return r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: kind, Groups: []int{0, 1}, FallbackToFull: fallback, Trigger: "manual"})
	}

	tk := run("full", false)
	if tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	bs := r.backups()
	if len(bs) != 2 || backupsOf(bs, "full") != 2 {
		t.Fatalf("%+v", bs)
	}
	lins, _ := catalog.ListLineages(context.Background(), r.sys)
	if len(lins) != 2 || lins[0].GroupID != 0 || lins[0].SystemIdentifier != "7000" || lins[1].GroupID != 1 || lins[1].SystemIdentifier != "7001" {
		t.Fatalf("the lineage is the system identifier of the instance that was backed up: %+v", lins)
	}
	runRow, err := catalog.RunOfTask(context.Background(), r.sys, tk.ID)
	if err != nil || runRow.State != "complete" || runRow.Kind != "full" || runRow.FinishedAt == nil {
		t.Fatalf("%+v %v", runRow, err)
	}
	groups, _ := catalog.RunGroups(context.Background(), r.sys, runRow.ID)
	var g1 groupDoc
	_ = json.Unmarshal(groups[1], &g1)
	if len(groups) != 2 || g1.State != "complete" || g1.Server != "b" || g1.Label == "" {
		t.Fatalf("the outcome of group 1 is in the run: %+v", g1)
	}

	// an incremental run lengthens the chains
	if tk = run("incremental", false); tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	bs = r.backups()
	if len(bs) != 4 || backupsOf(bs, "incremental") != 2 {
		t.Fatalf("%+v", bs)
	}
	for _, b := range bs {
		if b.Kind == "incremental" && (b.ParentLabel == nil || b.RunID == nil) {
			t.Fatalf("an incremental backup with no parent: %+v", b)
		}
	}

	// retention.incrementalPerFull caps the chain: after that many incremental backups the next one is a full backup, and the run says why
	if _, err := r.sys.Exec(context.Background(), `INSERT INTO kingres_cp.backup_retention (repository_id, policy, actor) VALUES ($1, '{"incrementalPerFull":1}'::jsonb, 't')`, r.repoID); err != nil {
		t.Fatal(err)
	}
	tk = run("incremental", false)
	if tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	bs = r.backups()
	if backupsOf(bs, "full") != 4 || backupsOf(bs, "incremental") != 2 {
		t.Fatalf("the chain was not capped: %d full, %d incremental", backupsOf(bs, "full"), backupsOf(bs, "incremental"))
	}
	runRow, _ = catalog.RunOfTask(context.Background(), r.sys, tk.ID)
	groups, _ = catalog.RunGroups(context.Background(), r.sys, runRow.ID)
	var g0 groupDoc
	_ = json.Unmarshal(groups[0], &g0)
	if g0.Kind != "full" || !strings.Contains(g0.Note, "incrementalPerFull") {
		t.Fatalf("%+v", g0)
	}
}

// The first backup after a restore is asked for with the trigger afterRestore, which the record of a run does not take: the run is recorded as asked for, and runs.
func TestTheRunAfterARestoreIsRecorded(t *testing.T) {
	fake := engine.NewFake()
	fake.Clock = steppingClock()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a"})
	initFake(t, r, fake)
	tk := r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0}, Trigger: "afterRestore"})
	if tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if run, err := catalog.RunOfTask(context.Background(), r.sys, tk.ID); err != nil || run.Trigger != "manual" || run.State != "complete" {
		t.Fatalf("%+v %v", run, err)
	}
}

// A group whose backup fails does not stop the others: the run is partial, the task fails and names the group, and what finished stays usable (design 20).
func TestARunWhereOneGroupFailsIsPartial(t *testing.T) {
	fake := engine.NewFake()
	fake.Clock = steppingClock()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a", 1: "b"})
	initFake(t, r, fake)
	fake.FailOn["Backup(1,"] = engine.Errorf(engine.CodeWALMissing, "the end segment of group 1 never came")
	tk := r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0, 1}, Trigger: "manual"})
	if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "run_partial" || !strings.Contains(tk.Error.Message, "group 1") {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	bs := r.backups()
	if len(bs) != 1 {
		t.Fatalf("%+v", bs)
	}
	runRow, _ := catalog.RunOfTask(context.Background(), r.sys, tk.ID)
	if runRow.State != "partial" {
		t.Fatalf("%s", runRow.State)
	}
	groups, _ := catalog.RunGroups(context.Background(), r.sys, runRow.ID)
	var g1 groupDoc
	_ = json.Unmarshal(groups[1], &g1)
	if g1.State != "failed" || g1.Code != engine.CodeWALMissing || g1.Error == "" {
		t.Fatalf("%+v", g1)
	}

	// no group with a backup at all is a failed run, not a partial one
	r2 := newRig(t, fake, fake, fake, map[int]string{0: "b"})
	r2.workers["b"].Instances = fakeInstances{map[int]string{}} // the server that the catalogue names does not run the primary
	initFake(t, r2, fake)
	tk = r2.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r2.repoID, Kind: "full", Groups: []int{0}, Trigger: "manual"})
	runRow, _ = catalog.RunOfTask(context.Background(), r2.sys, tk.ID)
	if tk.State != task.Failed || tk.Error.Code != "run_failed" || runRow.State != "failed" {
		t.Fatalf("%s %+v %s", tk.State, tk.Error, runRow.State)
	}
}

// A group that no server has the primary of ends that group, not the whole run (a failover that has not finished).
func TestAGroupWithoutAPrimaryIsReportedByName(t *testing.T) {
	fake := engine.NewFake()
	fake.Clock = steppingClock()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a"})
	initFake(t, r, fake)
	tk := r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0, 4}, Trigger: "manual"})
	if tk.State != task.Failed || tk.Error.Code != "run_partial" || !strings.Contains(tk.Error.Message, "group 4: group 4 has no active primary") {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if len(r.backups()) != 1 {
		t.Fatalf("%+v", r.backups())
	}
}

// A run that was cancelled or that failed before its end does not stay "running" in the catalogue.
func TestARunThatEndedEarlyIsNotLeftRunning(t *testing.T) {
	fake := engine.NewFake()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a"})
	initFake(t, r, fake)
	ctx := context.Background()
	id := int64(77)
	if _, err := catalog.StartRun(ctx, r.sys, &id, "manual", "full", r.repoID, "t"); err != nil {
		t.Fatal(err)
	}
	r.tasks.runOnFail(ctx, task.Task{ID: id, Kind: KindRun, State: task.Failed, Error: &task.Error{Code: task.CodeCanceled}})
	run, _ := catalog.RunOfTask(ctx, r.sys, id)
	if run.State != "canceled" || run.FinishedAt == nil {
		t.Fatalf("%+v", run)
	}
}

// A server that has a read rate of its own backs up at that rate (the override of backup.rateLimitMegabytesPerSecond for that server, 0 meaning none); the others keep the
// rate of the cluster.
func TestAServerBacksUpAtItsOwnRate(t *testing.T) {
	fake := engine.NewFake()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a", 1: "b"})
	ctx := context.Background()
	opts := RunOptions{RateLimitBytesPerSec: 50 << 20}
	if got := r.tasks.withServerRate(ctx, "a", opts); got.RateLimitBytesPerSec != 50<<20 {
		t.Fatalf("no override: %d", got.RateLimitBytesPerSec)
	}
	if _, err := r.sys.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ('backup.serverSettings', '{"a":{"rateLimitMegabytesPerSecond":7},"b":{"rateLimitMegabytesPerSecond":0}}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	for server, want := range map[string]int64{"a": 7 << 20, "b": 0, "c": 50 << 20} {
		if got := r.tasks.withServerRate(ctx, server, opts); got.RateLimitBytesPerSec != want {
			t.Errorf("server %s: %d, want %d", server, got.RateLimitBytesPerSec, want)
		}
	}
}
