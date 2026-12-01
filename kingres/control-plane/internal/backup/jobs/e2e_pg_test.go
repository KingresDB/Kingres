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

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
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
}
