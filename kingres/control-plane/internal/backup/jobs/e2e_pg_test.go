// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/tablerestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// TestMain lets this test binary stand in for the helper kingres-backup, which PostgreSQL runs as the archive command.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && (os.Args[1] == "push" || os.Args[1] == "fetch") {
		h := &archive.Helper{Stderr: os.Stderr}
		os.Exit(h.Main(context.Background(), os.Args[1:]))
	}
	os.Exit(m.Run())
}

// livePrimary is the primary of group 0 of a cluster of one server: an instance that archives through the helper and keeps WAL summaries, and the system database in the
// same instance.
type livePrimary struct {
	in *pgtest.Instance
	id int
}

func (l livePrimary) PrimaryOf(ctx context.Context, group int) (Primary, error) {
	if group != 0 {
		return Primary{}, ErrNoPrimaryHere
	}
	c, err := pgx.Connect(ctx, l.in.DSN("postgres"))
	if err != nil {
		return Primary{}, err
	}
	defer c.Close(context.WithoutCancel(ctx))
	var sid string
	if err := c.QueryRow(ctx, `SELECT system_identifier::text FROM pg_control_system()`).Scan(&sid); err != nil {
		return Primary{}, err
	}
	return Primary{SystemIdentifier: sid, Ref: engine.InstanceRef{ID: l.id, Role: "primary", BinDir: pgtest.BinDir(), Host: "127.0.0.1", Port: l.in.Port, User: instance.ServiceRole,
		Password: engine.Secret(pgtest.Password)}}, nil
}

type oneServer struct{}

func (oneServer) Servers(context.Context) ([]string, error) { return []string{"a"}, nil }
func (oneServer) Primaries(context.Context) (map[int]string, error) {
	return map[int]string{0: "a"}, nil
}

// The line of the tasks on a real instance: probe the repository, back up (full, then incremental) through the worker and the native engine, record the backups, verify
// the incremental backup at the levels 1 and 2 (the repository, then a restore into a scratch instance that answers queries), and expire nothing that is needed.
func TestTheTasksOnARealInstance(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in := pgtest.StartNoCleanup(t, nil)
	t.Cleanup(in.Stop)
	ctx := context.Background()
	dataDir := filepath.Join(in.Root, "kingresd")
	repoDir := filepath.Join(dataDir, "repo")
	for _, d := range []string{dataDir, repoDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	admin := in.Connect(t, "postgres")
	if _, err := admin.Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	tx, err := sys.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.PatchSettings(ctx, tx, []byte(`{"backup":{"switchWalSeconds":5,"checkpointFast":true}}`)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var sid string
	var major int
	if err := admin.QueryRow(ctx, `SELECT (SELECT system_identifier::text FROM pg_control_system()), current_setting('server_version_num')::int / 10000`).Scan(&sid, &major); err != nil {
		t.Fatal(err)
	}
	eng := native.New(native.Options{Helper: exe, DataDir: dataDir, BinDir: pgtest.BinDir(), ScratchRoot: filepath.Join(in.Root, "scratch")})
	cfg, _ := json.Marshal(map[string]any{"directory": repoDir, "base": dataDir, "acknowledgePlainDirectory": true})
	row, err := catalog.CreateRepository(ctx, sys, "main", "directory", cfg, nil, "c1", "t")
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := SpecOf(row, "c1")
	lr := spec.Repository(dataDir, []string{filepath.Join(dataDir, "instances")})
	if err := eng.RepositoryInit(ctx, lr, engine.Identity{ClusterID: "c1"}); err != nil {
		t.Fatal(err)
	}
	// archiving through the helper, as the managed block of backup.enable would set it up
	lin := engine.Lineage{Repository: lr, GroupID: 0, SystemIdentifier: sid}
	state := archive.State{Instance: 1, State: archive.StateActive, Repository: archive.RepoRef{Kind: "directory", Path: repoDir}, ClusterID: "c1", Lineage: lin.Ref(),
		Compression: archive.Gzip, CompressionLvl: 1, DeadlineSeconds: 30}
	for _, restore := range []bool{false, true} {
		if err := archive.WriteState(archive.StatePath(dataDir, restore, 1), state); err != nil {
			t.Fatal(err)
		}
	}
	archiveLine, _ := eng.ArchiveCommand(engine.InstanceRef{ID: 1}, lin)
	for _, kv := range [][2]string{{"archive_mode", "on"}, {"archive_command", archiveLine}, {"summarize_wal", "on"}, {"archive_timeout", "10s"}} {
		if _, err := admin.Exec(ctx, fmt.Sprintf("ALTER SYSTEM SET %s = '%s'", kv[0], strings.ReplaceAll(kv[1], "'", "''"))); err != nil {
			t.Fatal(err)
		}
	}
	_ = admin.Close(ctx)
	if err := in.Manager.Restart(ctx, 1); err != nil {
		t.Fatalf("restart: %v", err)
	}
	sys = in.Connect(t, sysdb.Database) // the restart ended the connection
	app := in.Connect(t, "postgres")
	if _, err := app.Exec(ctx, `CREATE TABLE t (id int PRIMARY KEY, v text); INSERT INTO t SELECT g, repeat('x', 50) FROM generate_series(1, 20000) g`); err != nil {
		t.Fatal(err)
	}

	w := &Worker{Self: "a", Engine: eng, Instances: livePrimary{in: in, id: 1}, DataDir: dataDir}
	tasks := &Tasks{Sys: func(ctx context.Context, f func(c *pgx.Conn) error) error {
		c, err := pgx.Connect(ctx, in.DSN(sysdb.Database))
		if err != nil {
			return err
		}
		defer c.Close(context.WithoutCancel(ctx))
		return f(c)
	}, Peers: &Dispatcher{Self: "a", Worker: w, Topology: oneServer{}}, Engine: eng, ClusterID: func() string { return "c1" }, DataDir: dataDir}
	tasks.PollEvery = 200e6
	teng, err := task.NewEngine(task.NewMemStore(), tasks.Definitions(), task.Options{Holder: "leader"})
	if err != nil {
		t.Fatal(err)
	}
	starter := &Starter{Engine: func() *task.Engine { return teng }}
	run := func(kind, st, sid string, input any) task.Task {
		tk, err := starter.Start(ctx, kind, st, sid, input, "tester")
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		starter.Wait()
		got, _ := teng.Get(ctx, tk.ID)
		return got
	}

	if tk := run(KindProbe, SubjectProbe, "1", ProbeInput{RepositoryID: row.ID}); tk.State != task.Done {
		t.Fatalf("probe: %s %+v", tk.State, tk.Error)
	}
	if got, _ := catalog.GetRepository(ctx, sys, row.ID); got.State != "ready" {
		t.Fatalf("%s %s", got.State, got.StateDetail)
	}

	runIn := func(kind string) RunInput {
		return RunInput{RepositoryID: row.ID, Kind: kind, Groups: []int{0}, Trigger: "manual"}
	}
	if tk := run(KindRun, SubjectRun, RunSubjectID, runIn("full")); tk.State != task.Done {
		t.Fatalf("full: %s %+v", tk.State, tk.Error)
	}
	if _, err := app.Exec(ctx, `INSERT INTO t SELECT g, repeat('y', 50) FROM generate_series(20001, 30000) g`); err != nil {
		t.Fatal(err)
	}
	if tk := run(KindRun, SubjectRun, RunSubjectID, runIn("incremental")); tk.State != task.Done {
		t.Fatalf("incremental: %s %+v", tk.State, tk.Error)
	}
	bs, _ := catalog.ListAllBackups(ctx, sys, catalog.BackupFilter{})
	if len(bs) != 2 || bs[0].Kind != "incremental" || bs[1].Kind != "full" || bs[0].ParentLabel == nil || *bs[0].ParentLabel != bs[1].Label || bs[0].PGMajor != major || bs[0].Files == 0 {
		t.Fatalf("%+v", bs)
	}
	lins, _ := catalog.ListLineages(ctx, sys)
	if len(lins) != 1 || lins[0].SystemIdentifier != sid {
		t.Fatalf("%+v", lins)
	}

	for _, level := range []int{1, 2} {
		tk := run(KindVerify, SubjectVerify, fmt.Sprint(bs[0].ID), VerifyInput{BackupID: bs[0].ID, Level: level})
		if tk.State != task.Done {
			t.Fatalf("verify level %d: %s %+v %s", level, tk.State, tk.Error, tk.Detail)
		}
		if b, _ := catalog.GetBackup(ctx, sys, bs[0].ID); b.State != "verified" {
			t.Fatalf("level %d: %s", level, b.State)
		}
	}
	// the expiry of a repository whose chain is the newest one and a verified one removes nothing
	if tk := run(KindExpire, SubjectExpire, "1", ExpireInput{RepositoryID: row.ID}); tk.State != task.Done || !strings.Contains(tk.Detail, "expired 0") {
		t.Fatalf("expire: %s %+v %q", tk.State, tk.Error, tk.Detail)
	}
	// the restore of a table and of a database to a restore point (design 15): a point is taken after more rows were written, then rows are deleted; the table comes back
	// under a new name with the rows of the point, the database as a new database, and the live objects stay as they are
	var pointLSN string
	if _, err := app.Exec(ctx, `INSERT INTO t SELECT g, repeat('z', 50) FROM generate_series(30001, 30500) g`); err != nil {
		t.Fatal(err)
	}
	if err := app.QueryRow(ctx, `SELECT pg_create_restore_point('rp-test')::text`).Scan(&pointLSN); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(ctx, `DELETE FROM t WHERE id > 100; SELECT pg_switch_wal()`); err != nil {
		t.Fatal(err)
	}
	pl, err := repo.ParseLSN(pointLSN)
	if err != nil {
		t.Fatal(err)
	}
	wantSeg := repo.SegmentName(1, pl, walSeg)
	for deadline := time.Now().Add(90 * time.Second); ; {
		st, err := eng.ArchiveStatus(ctx, lin)
		if err == nil && st.LastArchived >= wantSeg {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the segment %s of the restore point did not arrive in the archive", wantSeg)
		}
		time.Sleep(500 * time.Millisecond)
	}
	nodes, _ := json.Marshal([]map[string]any{{"nodeId": 1, "groupId": 0, "restoreLsn": pointLSN, "timeline": 1, "walArrived": true}})
	pt, err := catalog.UpsertRestorePoint(ctx, sys, catalog.RestorePoint{Name: "rp-test", TakenAt: time.Now().Add(-time.Minute), Trigger: "manual", Nodes: nodes, State: "taken", RepositoryID: &row.ID}, "t")
	if err != nil {
		t.Fatal(err)
	}
	tasks.Restorer = &tablerestore.Runner{Eng: eng, BinDir: pgtest.BinDir(), ScratchRoot: filepath.Join(in.Root, "scratch")}
	var rolesUsed []string
	tasks.RoleConn = func(ctx context.Context, db, role string) (*pgx.Conn, error) {
		rolesUsed = append(rolesUsed, role)
		return pgx.Connect(ctx, in.DSN(db))
	}
	st, err := eng.OpenStore(lr)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := eng.List(ctx, lin)
	if err != nil {
		t.Fatal(err)
	}
	planOf := func(req restoreplan.Request) restoreplan.Plan {
		t.Helper()
		in := restoreplan.Inputs{Request: req, Groups: map[int]restoreplan.Group{0: {GroupID: 0, Lineage: repo.Lineage{GroupID: 0, SystemIdentifier: sid}, Backups: recs}}, Store: st, Now: time.Now(),
			Point: &restoreplan.Point{ID: pt.ID, Name: pt.Name, TakenAt: pt.TakenAt, State: pt.State, Nodes: []restoreplan.PointNode{{NodeID: 1, GroupID: 0, RestoreLSN: pointLSN, Timeline: 1, WALArrived: true}}}}
		p, err := restoreplan.Build(ctx, in)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		return p
	}
	startRestore := func(kind string, req restoreplan.Request) task.Task {
		t.Helper()
		plan := planOf(req)
		var rrow catalog.Restore
		if err := tasks.Sys(ctx, func(c *pgx.Conn) error {
			var err error
			rrow, err = catalog.CreateRestore(ctx, c, req.Kind, req, plan, plan.Digest, "tester")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return run(kind, SubjectRestoreType, SubjectRestoreID, RestoreInput{RestoreID: rrow.ID, RepositoryID: row.ID, Plan: plan, Role: "tester"})
	}
	count := func(db, sql string) int {
		t.Helper()
		c := in.Connect(t, db)
		defer c.Close(ctx)
		var n int
		if err := c.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	rp := pt.ID
	pointTarget := restoreplan.Target{Type: restoreplan.TargetRestorePoint, RestorePointID: &rp}
	if tk := startRestore(KindRestoreTable, restoreplan.Request{Kind: restoreplan.KindTable, Target: pointTarget, Database: "postgres", Table: "public.t", NewName: "public.t_at_point"}); tk.State != task.Done {
		t.Fatalf("restore table: %s %+v", tk.State, tk.Error)
	}
	if n := count("postgres", `SELECT count(*) FROM public.t_at_point`); n != 30500 {
		t.Errorf("the restored table has %d rows, want 30500 (the rows of the point)", n)
	}
	if n := count("postgres", `SELECT count(*) FROM public.t`); n != 100 {
		t.Errorf("the live table has %d rows: the restore changed it", n)
	}
	// a name that is taken is refused and nothing changes
	if tk := startRestore(KindRestoreTable, restoreplan.Request{Kind: restoreplan.KindTable, Target: pointTarget, Database: "postgres", Table: "public.t", NewName: "public.t_at_point"}); tk.State != task.Failed ||
		tk.Error == nil || tk.Error.Code != "new_name_exists" {
		t.Fatalf("a restore under a taken name: %s %+v", tk.State, tk.Error)
	}
	if n := count("postgres", `SELECT count(*) FROM public.t_at_point`); n != 30500 {
		t.Errorf("the table under the taken name was changed: %d rows", n)
	}
	if tk := startRestore(KindRestoreDatabase, restoreplan.Request{Kind: restoreplan.KindDatabase, Target: pointTarget, Database: "postgres", NewName: "postgres_at_point"}); tk.State != task.Done {
		t.Fatalf("restore database: %s %+v", tk.State, tk.Error)
	}
	if n := count("postgres_at_point", `SELECT count(*) FROM public.t`); n != 30500 {
		t.Errorf("the restored database has %d rows in t, want 30500", n)
	}
	// the load ran as the role of the person who asked, every time
	if len(rolesUsed) == 0 {
		t.Error("no session of the signed-in role was opened")
	}
	for _, r := range rolesUsed {
		if r != "tester" {
			t.Errorf("a restore was loaded as the role %q, want tester", r)
		}
	}
	// the restores are recorded with their report, and the scratch place is gone
	var done, failed int
	if err := tasks.Sys(ctx, func(c *pgx.Conn) error {
		rs, err := catalog.ListRestores(ctx, c)
		for _, r := range rs {
			switch r.State {
			case "completed":
				done++
			case "failed":
				failed++
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if done != 2 || failed != 1 {
		t.Errorf("recorded restores: %d completed, %d failed; want 2 and 1", done, failed)
	}
	if left, _ := os.ReadDir(filepath.Join(in.Root, "scratch")); len(left) != 0 {
		var names []string
		for _, e := range left {
			names = append(names, e.Name())
		}
		t.Errorf("the scratch place is not empty: %v", names)
	}
}
