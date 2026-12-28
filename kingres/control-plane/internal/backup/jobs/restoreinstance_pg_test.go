// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// soloServer is a cluster of one server that runs the primary of group 1; with extra set it has a second server that no call reaches.
type soloServer struct {
	extra string
	// node answers the catalogue's node of the group (nil: the server cannot read the nodes).
	node func() (Node, error)
}

func (s soloServer) Servers(context.Context) ([]string, error) {
	if s.extra != "" {
		return []string{"a", s.extra}, nil
	}
	return []string{"a"}, nil
}
func (soloServer) Primaries(context.Context) (map[int]string, error) {
	return map[int]string{1: "a"}, nil
}

func (s soloServer) PrimaryNode(context.Context, int) (Node, error) {
	if s.node == nil {
		return Node{}, ErrNoNodeTopology
	}
	return s.node()
}

// recordingHooks stands for the catalogue, the standby service and the starter of the backup of a cluster.
type recordingHooks struct {
	mu    sync.Mutex
	calls []string
}

func (h *recordingHooks) note(s string) { h.mu.Lock(); h.calls = append(h.calls, s); h.mu.Unlock() }
func (h *recordingHooks) Claim(_ context.Context, g int, server string) error {
	h.note("claim " + server)
	_ = g
	return nil
}
func (h *recordingHooks) Resolve(context.Context) (ResolveReport, error) {
	h.note("resolve")
	return ResolveReport{PreparedLeft: 1}, nil
}
func (h *recordingHooks) RebuildStandbys(context.Context, int) error { h.note("standbys"); return nil }
func (h *recordingHooks) FirstBackup(_ context.Context, groups []int, _ string) (int64, error) {
	h.note("first backup")
	_ = groups
	return 4242, nil
}
func (h *recordingHooks) list() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.calls, ",")
}

type riFixture struct {
	t       *testing.T
	in      *pgtest.Instance // the instance of group 1: the one that is lost
	sys     *pgx.Conn
	dataDir string
	repoDir string
	eng     *native.Engine
	tasks   *Tasks
	teng    *task.Engine
	starter *Starter
	hooks   *recordingHooks
	repoID  int64
	lin     engine.Lineage
	label   string
	sysid   string
	// pointLSN is the LSN of the restore point rp1, taken after the backup and 1500 rows.
	pointLSN string
	// nodeFn answers the node of the catalogue; adopted counts the settings that the server was asked to complete (the calls of the step adopt that made a directory).
	nodeFn  func() (Node, error)
	adopted atomic.Int32
}

func newRIFixture(t *testing.T) *riFixture { return newRIFixtureWith(t, "") }

// newRIFixtureWith makes the fixture with a second server (named extra, when not empty) that cannot be reached.
func newRIFixtureWith(t *testing.T, extra string) *riFixture {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sysIn := pgtest.Start(t, nil)
	if _, err := sysIn.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := sysIn.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	in := pgtest.StartNoCleanup(t, nil)
	t.Cleanup(in.Stop)
	f := &riFixture{t: t, in: in, sys: sys, dataDir: filepath.Join(in.Root, "kingresd"), hooks: &recordingHooks{}}
	f.nodeFn = func() (Node, error) { return Node{ID: 1, Port: in.Port}, nil }
	f.repoDir = filepath.Join(f.dataDir, "repo")
	for _, d := range []string{f.dataDir, f.repoDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	c := in.Connect(t, "postgres")
	if err := c.QueryRow(ctx, `SELECT system_identifier::text FROM pg_control_system()`).Scan(&f.sysid); err != nil {
		t.Fatal(err)
	}
	f.eng = native.New(native.Options{Helper: exe, DataDir: f.dataDir, BinDir: pgtest.BinDir(), ScratchRoot: filepath.Join(in.Root, "sc")})
	cfg, _ := json.Marshal(map[string]any{"directory": f.repoDir, "base": f.dataDir, "acknowledgePlainDirectory": true})
	row, err := catalog.CreateRepository(ctx, sys, "main", "directory", cfg, nil, "c1", "t")
	if err != nil {
		t.Fatal(err)
	}
	f.repoID = row.ID
	spec, err := SpecOf(row, "c1")
	if err != nil {
		t.Fatal(err)
	}
	repository := spec.Repository(f.dataDir, []string{filepath.Join(f.dataDir, "instances")})
	f.lin = engine.Lineage{Repository: repository, GroupID: 1, SystemIdentifier: f.sysid}
	if err := f.eng.RepositoryInit(ctx, repository, engine.Identity{ClusterID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if err := enable.WriteServerConfig(f.dataDir, enable.ServerConfig{Repository: archive.RepoRef{Kind: "directory", Path: f.repoDir}, ClusterID: "c1", Compression: archive.Gzip,
		CompressionLvl: 1, DeadlineSeconds: 30, TimeoutSeconds: 3600, KeepDays: 1, Helper: exe}); err != nil {
		t.Fatal(err)
	}
	host := &restoreinst.ManagerHost{Manager: in.Manager, StateDir: f.dataDir, Dial: func(ctx context.Context, id int) (*pgx.Conn, error) { return in.ConnectRaw() }}
	if err := in.Manager.WriteRole(1, instance.Role{Group: 1, Role: instance.RolePrimary, Origin: instance.OriginOwn}); err != nil {
		t.Fatal(err)
	}
	if err := host.StageArchive(ctx, 1, f.lin.Ref(), archive.StateActive, true); err != nil {
		t.Fatal(err)
	}
	_ = c.Close(ctx)
	if err := in.Manager.Restart(ctx, 1); err != nil {
		t.Fatalf("restart: %v", err)
	}

	srv := &restoreinst.Server{Restorer: &restoreinst.Restorer{Engine: f.eng, Host: host}, Manager: in.Manager, DataDir: f.dataDir, Name: "a", BinDir: pgtest.BinDir(),
		Locate: func(group int) ([]restoreinst.Located, error) {
			// the role file says which group an instance serves: an instance directory that is gone has none
			role, exists, err := in.Manager.RoleOf(1)
			if err != nil || !exists || int(role.Group) != group {
				return nil, err
			}
			return []restoreinst.Located{{ID: 1, Role: role.Role}}, nil
		},
		AdoptDefaults: func(m instance.ManagedSettings) (instance.ManagedSettings, error) {
			f.adopted.Add(1)
			m.ListenAddresses, m.MaxConnections = "127.0.0.1", 50
			return m, nil
		}}
	w := &Worker{Self: "a", Engine: f.eng, Instances: fakeInstances{}, DataDir: f.dataDir, Restore: srv}
	disp := &Dispatcher{Self: "a", Worker: w, Topology: soloServer{extra: extra, node: func() (Node, error) { return f.nodeFn() }}, Call: func(_ context.Context, server, _, _ string, _, _ any) error {
		return errors.New("the connection to " + server + " broke")
	}}
	f.tasks = &Tasks{Sys: func(ctx context.Context, fn func(c *pgx.Conn) error) error {
		cc, err := pgx.Connect(ctx, sysIn.DSN(sysdb.Database))
		if err != nil {
			return err
		}
		defer cc.Close(context.WithoutCancel(ctx))
		return fn(cc)
	}, Peers: disp, Restore: disp, Hooks: f.hooks, Engine: f.eng, ClusterID: func() string { return "c1" }, DataDir: f.dataDir, Self: "a", PollEvery: 200 * time.Millisecond,
		ArchiveWait: 90 * time.Second}
	f.teng, err = task.NewEngine(task.NewMemStore(), f.tasks.Definitions(), task.Options{Holder: "leader"})
	if err != nil {
		t.Fatal(err)
	}
	f.tasks.CancelTask = func(ctx context.Context, id int64) error { return f.teng.Cancel(ctx, id) }
	f.starter = &Starter{Engine: func() *task.Engine { return f.teng }}
	return f
}

func (f *riFixture) exec(c *pgx.Conn, q string) {
	f.t.Helper()
	if _, err := c.Exec(context.Background(), q); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

func (f *riFixture) count() int {
	f.t.Helper()
	c, err := f.in.ConnectRaw()
	if err != nil {
		f.t.Fatal(err)
	}
	defer c.Close(context.Background())
	var n int
	if err := c.QueryRow(context.Background(), `SELECT count(*) FROM t`).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// fill makes a table, a full backup, and rows after it: 2200 of them are archived, 100 are not (the instance is then lost as a crash loses it).
func (f *riFixture) fill() {
	f.t.Helper()
	ctx := context.Background()
	c, err := f.in.ConnectRaw()
	if err != nil {
		f.t.Fatal(err)
	}
	defer c.Close(ctx)
	f.exec(c, `CREATE TABLE t (id int PRIMARY KEY, v text)`)
	f.exec(c, `INSERT INTO t SELECT g, repeat('x', 40) FROM generate_series(1, 1000) g`)
	f.exec(c, `CHECKPOINT`)
	inst := engine.InstanceRef{ID: 1, Role: "primary", BinDir: pgtest.BinDir(), Host: "127.0.0.1", Port: f.in.Port, User: instance.ServiceRole, Password: engine.Secret(pgtest.Password)}
	ref, err := f.eng.Backup(ctx, inst, f.lin, engine.Full, engine.BackupOpts{Fast: true, SwitchWALInterval: 2 * time.Second, EndSegmentDeadline: 90 * time.Second, WorkDir: filepath.Join(f.in.Root, "work")})
	if err != nil {
		f.t.Fatal(err)
	}
	f.label = ref.Label
	f.exec(c, `INSERT INTO t SELECT g, 'b' FROM generate_series(1001, 1500) g`)
	if err := c.QueryRow(ctx, `SELECT pg_create_restore_point('rp1')::text`).Scan(&f.pointLSN); err != nil {
		f.t.Fatal(err)
	}
	f.exec(c, `INSERT INTO t SELECT g, 'c' FROM generate_series(1501, 2200) g`)
	var name string
	if err := c.QueryRow(ctx, `SELECT pg_walfile_name(pg_current_wal_lsn()), pg_switch_wal()::text`).Scan(&name, new(string)); err != nil {
		f.t.Fatal(err)
	}
	for end := time.Now().Add(60 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		var last string
		if err := c.QueryRow(ctx, `SELECT coalesce(last_archived_wal, '') FROM pg_stat_archiver`).Scan(&last); err == nil && last >= name {
			break
		}
		if time.Now().After(end) {
			f.t.Fatalf("the segment %s was not archived", name)
		}
	}
	f.exec(c, `INSERT INTO t SELECT g, 'd' FROM generate_series(2201, 2300) g`)
	if err := f.in.Manager.StopImmediate(ctx, 1); err != nil {
		f.t.Fatal(err)
	}
}

// start records the restore and starts the task for a plan whose target is target.
func (f *riFixture) start(target restoreplan.GroupTarget) (task.Task, int64) {
	f.t.Helper()
	ctx := context.Background()
	st, err := f.eng.ArchiveStatus(ctx, f.lin)
	if err != nil || st.LastArchived == "" {
		f.t.Fatalf("%+v %v", st, err)
	}
	plan := restoreplan.Plan{Kind: restoreplan.KindInstance, Digest: "d", Servers: []restoreplan.ServerPlan{{ServerID: "a", DiskNeededBytes: 1 << 20}},
		Groups: []restoreplan.GroupPlan{{GroupID: 1, SystemIdentifier: f.sysid, Backups: []string{f.label}, Target: target, LastArchivedSegment: st.LastArchived}}}
	g := 1
	plan.Request = restoreplan.Request{Kind: restoreplan.KindInstance, Target: restoreplan.Target{Type: restoreplan.TargetLatest}, GroupID: &g}
	row, err := catalog.CreateRestore(ctx, f.sys, "instance", plan.Request, plan, "d", "alice")
	if err != nil {
		f.t.Fatal(err)
	}
	tk, err := f.starter.Start(ctx, KindRestoreInstance, SubjectRestoreType, SubjectRestoreID, RestoreInstanceInput{RestoreID: row.ID, RepositoryID: f.repoID, GroupID: 1, Plan: plan, Role: "alice"}, "alice")
	if err != nil {
		f.t.Fatal(err)
	}
	f.starter.Wait()
	got, _ := f.teng.Get(ctx, tk.ID)
	return got, row.ID
}

func (f *riFixture) end(kind string, in RestoreEndInput) task.Task {
	f.t.Helper()
	ctx := context.Background()
	if kind == KindRestoreRollback && in.RestoreTaskID != 0 {
		// as the service does: the paused restore is ended first, which frees the subject (a task that an earlier rollback ended is left)
		if cur, err := f.starter.TaskOf(ctx, in.RestoreTaskID); err == nil && cur.State == task.Paused {
			if err := f.starter.CancelPaused(ctx, in.RestoreTaskID); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	tk, err := f.starter.Start(ctx, kind, SubjectRestoreType, SubjectRestoreID, in, "alice")
	if err != nil {
		f.t.Fatal(err)
	}
	f.starter.Wait()
	got, _ := f.teng.Get(ctx, tk.ID)
	return got
}

func TestRestoreOfAnInstanceThroughTheTask(t *testing.T) {
	f := newRIFixture(t)
	ctx := context.Background()
	f.fill()
	data, _ := f.in.Manager.DataDir(1)

	tk, restoreID := f.start(restoreplan.GroupTarget{Kind: "latest"})
	if tk.State != task.Done {
		t.Fatalf("the restore: %s %+v (%s)", tk.State, tk.Error, tk.Detail)
	}
	if n := f.count(); n != 2200 {
		t.Fatalf("the restored group has %d rows, want the 2200 that were archived", n)
	}
	if got := f.hooks.list(); got != "claim a,resolve,standbys" {
		t.Fatalf("the cluster hooks were called as %q", got)
	}
	if f.adopted.Load() != 0 {
		t.Fatal("the instance directory was made again although the instance was there")
	}
	if _, held := f.in.Manager.Restoring(1); held {
		t.Fatal("the restoring mark stayed on the instance")
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker of the restore stayed: the fence did not end")
	}
	j, ok, _ := restorestate.ReadJournal(f.dataDir)
	if !ok || !j.IsPromoted(1) || !j.Done("archive") {
		t.Fatalf("the journal: %+v", j)
	}
	c, _ := f.in.ConnectRaw()
	var mode, rec string
	_ = c.QueryRow(ctx, `SELECT current_setting('archive_mode'), current_setting('recovery_target_lsn')`).Scan(&mode, &rec)
	_ = c.Close(ctx)
	if mode != "always" || rec != "" {
		t.Fatalf("archive_mode %q, recovery_target_lsn %q: the temporary options must be gone", mode, rec)
	}
	row, err := catalog.GetRestore(ctx, f.sys, restoreID)
	if err != nil || row.State != "completed" {
		t.Fatalf("%+v %v", row, err)
	}
	var rep restoreReport
	if err := json.Unmarshal(row.Result, &rep); err != nil || rep.Timeline < 2 || len(rep.OldDirs) != 1 || rep.OldDirs[0].Bytes == 0 || rep.FirstBackup != 0 || !rep.FirstBackupPending || rep.Resolve == nil || rep.Resolve.PreparedLeft != 1 {
		t.Fatalf("the report: %+v %v", rep, err)
	}
	f.wantFirstBackup(restoreID)
	if _, err := os.Stat(data + ".before-restore-" + itoa(restoreID)); err != nil {
		t.Fatalf("the old data directory was not kept: %v", err)
	}

	// a rollback of a restore whose instance was promoted is refused, and changes nothing
	rbIn := RestoreEndInput{RestoreID: restoreID, RepositoryID: f.repoID, GroupID: 1, Plan: restoreplan.Plan{Groups: []restoreplan.GroupPlan{{GroupID: 1, SystemIdentifier: f.sysid, Backups: []string{f.label}}}}, Role: "alice"}
	if rb := f.end(KindRestoreRollback, rbIn); rb.State != task.Failed || rb.Error == nil || !strings.Contains(rb.Error.Message, "promoted") {
		t.Fatalf("a rollback after the promotion: %s %+v", rb.State, rb.Error)
	}
	if n := f.count(); n != 2200 {
		t.Fatalf("the refused rollback changed the group: %d rows", n)
	}

	// the cleanup removes it, on request
	in := RestoreEndInput{RestoreID: restoreID, RepositoryID: f.repoID, GroupID: 1, Plan: restoreplan.Plan{Groups: []restoreplan.GroupPlan{{GroupID: 1, SystemIdentifier: f.sysid, Backups: []string{f.label}}}}, Role: "alice"}
	if tk := f.end(KindRestoreCleanup, in); tk.State != task.Done {
		t.Fatalf("the cleanup: %s %+v", tk.State, tk.Error)
	}
	if _, err := os.Stat(data + ".before-restore-" + itoa(restoreID)); err == nil {
		t.Fatal("the cleanup left the old data directory")
	}
	if _, ok, _ := restorestate.ReadJournal(f.dataDir); ok {
		t.Fatal("the cleanup left the journal")
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

// A failure after the point of no return pauses the task and leaves the marker and the old directory; the rollback puts the old instance back.
func TestAFailureAfterThePointOfNoReturnPausesAndRollbackPutsTheOldInstanceBack(t *testing.T) {
	f := newRIFixture(t)
	ctx := context.Background()
	f.fill()
	data, _ := f.in.Manager.DataDir(1)

	tk, restoreID := f.start(restoreplan.GroupTarget{Kind: "name", Value: "nosuchpoint", Timeline: 1})
	if tk.State != task.Paused {
		t.Fatalf("a failure after the stop must pause the task, got %s %+v", tk.State, tk.Error)
	}
	if tk.Mark != MarkCommitted {
		t.Fatalf("mark %q", tk.Mark)
	}
	if m, ok, _ := restorestate.ReadMarker(f.dataDir); !ok || m.RestoreID != restoreID || m.Scope != restorestate.ScopeGroup || m.GroupID != 1 {
		t.Fatalf("the marker must hold while the restore is paused: %+v %v", m, ok)
	}
	if _, held := f.in.Manager.Restoring(1); !held {
		t.Fatal("nothing holds the instance while the restore is paused: the supervisor could start the wrong directory")
	}
	if err := f.in.Manager.Start(ctx, 1); err == nil {
		t.Fatal("the supervisor started an instance that a paused restore holds")
	}
	if _, err := os.Stat(data + ".before-restore-" + itoa(restoreID)); err != nil {
		t.Fatalf("the old directory must be there: %v", err)
	}

	in := RestoreEndInput{RestoreID: restoreID, RepositoryID: f.repoID, GroupID: 1, Plan: restoreplan.Plan{Groups: []restoreplan.GroupPlan{{GroupID: 1, SystemIdentifier: f.sysid, Backups: []string{f.label}}}},
		RestoreTaskID: tk.ID, Role: "alice"}
	if rb := f.end(KindRestoreRollback, in); rb.State != task.Done {
		t.Fatalf("the rollback: %s %+v", rb.State, rb.Error)
	}
	if n := f.count(); n != 2300 {
		t.Fatalf("the old instance has %d rows, want all 2300: the restore never started or changed it", n)
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker stayed after the rollback")
	}
	row, _ := catalog.GetRestore(ctx, f.sys, restoreID)
	if row.State != "rolledBack" {
		t.Fatalf("the restore row is %q", row.State)
	}
	if ended, _ := f.teng.Get(ctx, tk.ID); ended.State == task.Paused {
		t.Fatalf("the paused restore was not ended by the rollback: %s", ended.State)
	}
}

// A restore of the map group is refused before anything is touched.
func TestAnInstanceRestoreOfTheMapGroupChangesNothing(t *testing.T) {
	f := newRIFixture(t)
	in := RestoreInstanceInput{RestoreID: 1, RepositoryID: f.repoID, GroupID: 0, Plan: restoreplan.Plan{Groups: []restoreplan.GroupPlan{{GroupID: 0, Backups: []string{"x"}, Target: restoreplan.GroupTarget{Kind: "latest"}}}}}
	tk, err := f.starter.Start(context.Background(), KindRestoreInstance, SubjectRestoreType, SubjectRestoreID, in, "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.starter.Wait()
	got, _ := f.teng.Get(context.Background(), tk.ID)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != "target_not_allowed" {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("a marker was written for a restore that was refused")
	}
}

// A server that cannot take the marker refuses the restore before anything is stopped, swapped or written: a failover of the group could still be decided there.
func TestARestoreIsRefusedWhenAServerCannotBeFenced(t *testing.T) {
	f := newRIFixtureWith(t, "b")
	f.fill()
	data, _ := f.in.Manager.DataDir(1)
	tk, restoreID := f.start(restoreplan.GroupTarget{Kind: "latest"})
	if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "server_requirement_missing" {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if tk.Mark == MarkCommitted {
		t.Fatal("the task was committed although a server was not fenced")
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker stayed on the server that took it: the failed restore must lift it")
	}
	if _, held := f.in.Manager.Restoring(1); held {
		t.Fatal("the instance was marked restoring")
	}
	for _, d := range []string{data + ".restore-" + itoa(restoreID), data + ".before-restore-" + itoa(restoreID)} {
		if _, err := os.Stat(d); err == nil {
			t.Fatalf("%s exists: nothing may be made before every server holds the marker", d)
		}
	}
	row, _ := catalog.GetRestore(context.Background(), f.sys, restoreID)
	if row.State != "failed" {
		t.Fatalf("the restore row is %q", row.State)
	}
}

// Design 14, the instance directory that is gone: the server was reinstalled, the whole directory of the instance is removed, and the task makes it again from the node of the
// catalogue (the node id and the port) and the server's defaults before the check of the server, then restores as for any instance. There is no old directory to keep.
func TestRestoreOfAnInstanceOntoAServerWhoseInstanceDirectoryIsGone(t *testing.T) {
	f := newRIFixture(t)
	ctx := context.Background()
	f.fill()
	port := f.in.Port
	dir, _ := f.in.Manager.Dir(1)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if f.in.Manager.Exists(1) {
		t.Fatal("the instance still exists")
	}
	data, _ := f.in.Manager.DataDir(1)

	tk, restoreID := f.start(restoreplan.GroupTarget{Kind: "latest"})
	if tk.State != task.Done {
		t.Fatalf("the restore: %s %+v (%s)", tk.State, tk.Error, tk.Detail)
	}
	if f.adopted.Load() != 1 {
		t.Fatalf("the settings of the server were asked for %d times, want once", f.adopted.Load())
	}
	if n := f.count(); n != 2200 {
		t.Fatalf("the restored group has %d rows, want the 2200 that were archived", n)
	}
	st, err := f.in.Manager.Settings(1)
	if err != nil || st.Port != port || st.ListenAddresses != "127.0.0.1" {
		t.Fatalf("the settings of the made instance: %+v %v", st, err)
	}
	if role, ok, _ := f.in.Manager.RoleOf(1); !ok || role.Role != instance.RolePrimary || role.Group != 1 || role.Origin != instance.OriginCopy {
		t.Fatalf("the role file: %+v", role)
	}
	j, ok, _ := restorestate.ReadJournal(f.dataDir)
	if !ok || !j.Done("adopt") || !strings.Contains(j.StepDetail("adopt"), "made") || !j.IsPromoted(1) {
		t.Fatalf("the journal: %+v", j)
	}
	if _, err := os.Stat(data + ".before-restore-" + itoa(restoreID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an old directory that never was: %v", err)
	}
	if up, err := f.in.Manager.Running(ctx, 1); err != nil || !up {
		t.Fatalf("the restored instance does not run: %v %v", up, err)
	}
	if got := f.hooks.list(); got != "claim a,resolve,standbys" {
		t.Fatalf("the cluster hooks were called as %q", got)
	}
	row, err := catalog.GetRestore(ctx, f.sys, restoreID)
	if err != nil || row.State != "completed" {
		t.Fatalf("%+v %v", row, err)
	}
}

// A catalogue that cannot say which node the group has stops the restore before the marker is relied on and before anything is stopped.
func TestARestoreOntoAMissingInstanceDirectoryStopsWhenTheCatalogueCannotBeRead(t *testing.T) {
	f := newRIFixture(t)
	f.fill()
	dir, _ := f.in.Manager.Dir(1)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	f.nodeFn = func() (Node, error) { return Node{}, errors.New("the catalogue does not answer") }
	tk, restoreID := f.start(restoreplan.GroupTarget{Kind: "latest"})
	if tk.State != task.Failed || tk.Mark == MarkCommitted || f.adopted.Load() != 0 {
		t.Fatalf("%s %+v mark %q adopted %d", tk.State, tk.Error, tk.Mark, f.adopted.Load())
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker stayed")
	}
	if f.in.Manager.Exists(1) {
		t.Fatal("a directory was made although the node could not be read")
	}
	row, _ := catalog.GetRestore(context.Background(), f.sys, restoreID)
	if row.State != "failed" {
		t.Fatalf("the restore row is %q", row.State)
	}
}
