// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreinst_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && (os.Args[1] == "push" || os.Args[1] == "fetch") {
		h := &archive.Helper{Stderr: os.Stderr}
		os.Exit(h.Main(context.Background(), os.Args[1:]))
	}
	os.Exit(m.Run())
}

// rig is one instance of a lineage with archiving on through the helper (this test binary), a repository directory, and a restorer over the instance manager.
type rig struct {
	t       *testing.T
	in      *pgtest.Instance
	eng     *native.Engine
	stateDr string
	repoDir string
	lin     engine.Lineage
	host    *restoreinst.ManagerHost
	rs      *restoreinst.Restorer
	major   int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in := pgtest.StartNoCleanup(t, nil)
	t.Cleanup(in.Stop)
	r := &rig{t: t, in: in, stateDr: filepath.Join(in.Root, "kingresd"), repoDir: filepath.Join(in.Root, "repository")}
	for _, d := range []string{r.stateDr, r.repoDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	var ver int
	var sysid string
	if err := c.QueryRow(ctx, `SELECT current_setting('server_version_num')::int, (SELECT system_identifier::text FROM pg_control_system())`).Scan(&ver, &sysid); err != nil {
		t.Fatal(err)
	}
	r.major = ver / 10000
	r.eng = native.New(native.Options{Helper: exe, DataDir: r.stateDr, BinDir: pgtest.BinDir(), ScratchRoot: filepath.Join(in.Root, "sc")})
	repository := engine.Repository{Name: "main", Kind: "directory", Directory: r.repoDir, AcknowledgePlainDirectory: true, ClusterID: "cluster-test", Encryption: engine.EncryptionNone}
	r.lin = engine.Lineage{Repository: repository, GroupID: 0, SystemIdentifier: sysid}
	if err := r.eng.RepositoryInit(ctx, repository, engine.Identity{ClusterID: "cluster-test"}); err != nil {
		t.Fatal(err)
	}
	if err := enable.WriteServerConfig(r.stateDr, enable.ServerConfig{Repository: archive.RepoRef{Kind: "directory", Path: r.repoDir}, ClusterID: "cluster-test", Compression: archive.Gzip,
		CompressionLvl: 1, DeadlineSeconds: 30, TimeoutSeconds: 3600, KeepDays: 1, Helper: exe}); err != nil {
		t.Fatal(err)
	}
	r.host = &restoreinst.ManagerHost{Manager: in.Manager, StateDir: r.stateDr, Dial: func(ctx context.Context, id int) (*pgx.Conn, error) { return in.ConnectRaw() }}
	r.rs = &restoreinst.Restorer{Engine: r.eng, Host: r.host}
	if err := r.host.StageArchive(ctx, 1, r.lin.Ref(), archive.StateActive, true); err != nil {
		t.Fatal(err)
	}
	// archive_mode is read at the start (design 9.3): the one restart
	_ = c.Close(ctx)
	if err := in.Manager.Restart(ctx, 1); err != nil {
		t.Fatalf("restart: %v", err)
	}
	return r
}

func (r *rig) conn() *pgx.Conn {
	r.t.Helper()
	c, err := r.in.ConnectRaw()
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func (r *rig) exec(c *pgx.Conn, q string) {
	r.t.Helper()
	if _, err := c.Exec(context.Background(), q); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
}

func (r *rig) count(c *pgx.Conn) int {
	r.t.Helper()
	var n int
	if err := c.QueryRow(context.Background(), `SELECT count(*) FROM t`).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// archived closes the segment and waits until PostgreSQL has archived it; it returns the LSN that the switch returned.
func (r *rig) archived(c *pgx.Conn) string {
	r.t.Helper()
	var name, lsn string
	if err := c.QueryRow(context.Background(), `SELECT pg_walfile_name(pg_current_wal_lsn()), pg_switch_wal()::text`).Scan(&name, &lsn); err != nil {
		r.t.Fatal(err)
	}
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		var last string
		if err := c.QueryRow(context.Background(), `SELECT coalesce(last_archived_wal, '') FROM pg_stat_archiver`).Scan(&last); err == nil && last >= name {
			return lsn
		}
	}
	r.t.Fatalf("the segment %s was not archived", name)
	return ""
}

func (r *rig) backup() engine.BackupRef {
	r.t.Helper()
	inst := engine.InstanceRef{ID: 1, Role: "primary", BinDir: pgtest.BinDir(), Host: "127.0.0.1", Port: r.in.Port, User: "kingresd", Password: engine.Secret(pgtest.Password)}
	ref, err := r.eng.Backup(context.Background(), inst, r.lin, engine.Full, engine.BackupOpts{Fast: true, SwitchWALInterval: 2 * time.Second, EndSegmentDeadline: 90 * time.Second,
		WorkDir: filepath.Join(r.in.Root, "work")})
	if err != nil {
		r.t.Fatal(err)
	}
	return ref
}

// inRepository says whether an object whose name starts with prefix is in the repository directory.
func (r *rig) inRepository(prefix string) bool {
	found := false
	_ = filepath.WalkDir(r.repoDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), prefix) {
			found = true
		}
		return nil
	})
	return found
}

func (r *rig) params(ref engine.BackupRef, target engine.RecoveryTarget, want string) restoreinst.Params {
	return restoreinst.Params{InstanceID: 1, RestoreID: 7, Backup: ref, Target: target, WantLSN: want, BinDir: pgtest.BinDir(), PausedTimeout: 2 * time.Minute}
}

// fill makes the history that every test restores: n1 rows in the backup, n2 rows after it up to the restore point rp1, n3 rows after the point (archived), n4 rows that
// are not archived.
func (r *rig) fill() (ref engine.BackupRef, pointLSN string, n1, n2, n3, n4 int) {
	r.t.Helper()
	c := r.conn()
	r.exec(c, `CREATE TABLE t (id int PRIMARY KEY, v text)`)
	r.exec(c, `INSERT INTO t SELECT g, repeat('x', 40) FROM generate_series(1, 1000) g`)
	r.exec(c, `CHECKPOINT`)
	ref = r.backup()
	r.exec(c, `INSERT INTO t SELECT g, 'b' FROM generate_series(1001, 1500) g`)
	if err := c.QueryRow(context.Background(), `SELECT pg_create_restore_point('rp1')::text`).Scan(&pointLSN); err != nil {
		r.t.Fatal(err)
	}
	r.exec(c, `INSERT INTO t SELECT g, 'c' FROM generate_series(1501, 2200) g`)
	r.archived(c)
	r.exec(c, `INSERT INTO t SELECT g, 'd' FROM generate_series(2201, 2300) g`)
	return ref, pointLSN, 1000, 500, 700, 100
}

// stop ends the instance as a loss does: no orderly shutdown (a clean stop archives the segment it was writing, and then nothing is left unarchived).
func (r *rig) stop() {
	r.t.Helper()
	if err := r.in.Manager.StopImmediate(context.Background(), 1); err != nil {
		r.t.Fatal(err)
	}
}

func TestRestoreToANamedPointThenPromote(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	ref, point, _, _, _, _ := r.fill()
	r.stop()
	p := r.params(ref, engine.RecoveryTarget{Kind: engine.TargetName, Value: "rp1", Timeline: 1}, point)
	data, _ := r.host.DataDir(1)

	if err := r.rs.Prepare(ctx, p); err != nil {
		t.Fatal(err)
	}
	// the old directory is as it was stopped, and the restored one is beside it
	if _, err := os.Stat(data + ".restore-7"); err != nil {
		t.Fatalf("the restored directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data+".restore-7", "postgresql.auto.conf")); err == nil {
		t.Fatal("postgresql.auto.conf survived the restore: it would beat the managed file")
	}
	if err := r.rs.Swap(ctx, p, r.lin.Ref()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(data + ".before-restore-7"); err != nil {
		t.Fatalf("the old directory was not kept: %v", err)
	}
	if err := r.rs.Swap(ctx, p, r.lin.Ref()); err != nil {
		t.Fatalf("a swap that happened is repeatable: %v", err)
	}
	reached, err := r.rs.StartPaused(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PostgreSQL %d paused at %s (point %s)", r.major, reached, point)
	c := r.conn()
	if n := r.count(c); n != 1500 {
		t.Fatalf("at the point the table has %d rows, want 1500", n)
	}
	var rec bool
	if err := c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&rec); err != nil || !rec {
		t.Fatalf("paused at the target means still in recovery: %v %v", rec, err)
	}
	_ = c.Close(ctx)

	tli, err := r.rs.Promote(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if tli != 2 {
		t.Fatalf("the new timeline is %d, want 2", tli)
	}
	if again, err := r.rs.Promote(ctx, p); err != nil || again != 2 {
		t.Fatalf("a promotion that happened is repeatable: %d %v", again, err)
	}
	c = r.conn()
	if n := r.count(c); n != 1500 {
		t.Fatalf("after the promotion the table has %d rows, want 1500", n)
	}
	r.exec(c, `INSERT INTO t SELECT g, 'new' FROM generate_series(5001, 5100) g`)
	_ = c.Close(ctx)
	// R20: the history file and the segments of the new timeline are held back until the restore releases the archive
	time.Sleep(3 * time.Second)
	if r.inRepository("00000002") {
		t.Fatal("a file of the new timeline reached the repository while the archive was held")
	}
	if err := r.rs.Rollback(ctx, p, r.lin.Ref(), true); !errors.Is(err, restoreinst.ErrPromoted) {
		t.Fatalf("a rollback after the promotion must be refused with ErrPromoted, got %v", err)
	}
	if _, err := os.Stat(data + ".before-restore-7"); err != nil {
		t.Fatalf("the refused rollback touched the old directory: %v", err)
	}

	if err := r.rs.Settle(ctx, p, r.lin.Ref(), true); err != nil {
		t.Fatal(err)
	}
	c = r.conn()
	for _, kv := range [][2]string{{"archive_mode", "always"}, {"summarize_wal", "on"}, {"recovery_target_name", ""}, {"hot_standby", "on"}} {
		var v string
		if err := c.QueryRow(ctx, `SELECT current_setting($1)`, kv[0]).Scan(&v); err != nil {
			t.Fatal(err)
		}
		if v != kv[1] {
			t.Fatalf("after Settle %s = %q, want %q (the temporary options must be gone)", kv[0], v, kv[1])
		}
	}
	r.exec(c, `SELECT pg_switch_wal()`)
	deadline := time.Now().Add(60 * time.Second)
	for !r.inRepository("00000002.history") {
		if time.Now().After(deadline) {
			t.Fatal("the history file of the new timeline never reached the repository after the release")
		}
		time.Sleep(500 * time.Millisecond)
	}
	if n := r.count(c); n != 1600 {
		t.Fatalf("the settled instance has %d rows, want 1600", n)
	}
	_ = c.Close(ctx)

	size, err := r.rs.OldSize(p)
	if err != nil || size == 0 {
		t.Fatalf("the old directory has size %d: %v", size, err)
	}
	r.stop()
	if err := r.rs.Cleanup(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(data + ".before-restore-7"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Cleanup left the old directory: %v", err)
	}
}

func TestRestoreToTheEndOfTheArchive(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	ref, _, _, _, _, _ := r.fill()
	r.stop()
	p := r.params(ref, engine.RecoveryTarget{Kind: engine.TargetLatest, Timeline: 1}, "")
	if err := r.rs.Prepare(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := r.rs.Swap(ctx, p, r.lin.Ref()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rs.StartPaused(ctx, p); err != nil {
		t.Fatal(err)
	}
	// down between the replay and the promotion: the promotion cannot be made until the instance was started again, and the start replays to the pause once more
	if err := r.host.Stop(ctx, p.InstanceID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rs.Promote(ctx, p); err == nil {
		t.Fatal("an instance that is down was promoted")
	}
	if _, err := r.rs.StartPaused(ctx, p); err != nil {
		t.Fatal(err)
	}
	tl, err := r.rs.Promote(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := r.rs.Promote(ctx, p); err != nil || again != tl {
		t.Fatalf("a second promotion: %d %v, want %d", again, err, tl)
	}
	// a restore that goes on after a kingresd was started again asks for the start once more: the promoted instance, which went down with it, runs again
	if err := r.host.Stop(ctx, p.InstanceID); err != nil {
		t.Fatal(err)
	}
	if reached, err := r.rs.StartPaused(ctx, p); err != nil || reached != "promoted" {
		t.Fatalf("%q %v", reached, err)
	}
	if up, err := r.host.Running(ctx, p.InstanceID); err != nil || !up {
		t.Fatalf("the promoted instance does not run: %v %v", up, err)
	}
	c := r.conn()
	// everything archived is back (rows up to 2200), what was not archived (the last 100) is the bound of an instance restore
	if n := r.count(c); n != 2200 {
		t.Fatalf("a restore to the end of the archive has %d rows, want 2200", n)
	}
}

func TestRollbackBeforeThePromotionPutsTheOldDirectoryBack(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	ref, point, _, _, _, _ := r.fill()
	r.stop()
	data, _ := r.host.DataDir(1)
	marker := filepath.Join(data, "base", "kept-by-the-test")
	if err := os.WriteFile(marker, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := r.params(ref, engine.RecoveryTarget{Kind: engine.TargetName, Value: "rp1", Timeline: 1}, point)
	if err := r.rs.Prepare(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := r.rs.Swap(ctx, p, r.lin.Ref()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the restored directory carries a file of the old one")
	}
	if _, err := r.rs.StartPaused(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := r.rs.Rollback(ctx, p, r.lin.Ref(), true); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "old" {
		t.Fatalf("the old directory is not back: %v", err)
	}
	if err := r.in.Manager.Start(ctx, 1); err != nil {
		t.Fatalf("the old instance does not start: %v", err)
	}
	c := r.conn()
	if n := r.count(c); n != 2300 {
		t.Fatalf("the old instance has %d rows, want all 2300 (it was never started or changed by the restore)", n)
	}
	if _, err := os.Stat(data + ".failed-restore-7"); err != nil {
		t.Fatalf("the restored directory was not kept for inspection: %v", err)
	}
}

func TestAShortArchiveIsNeverPromoted(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	ref, _, _, _, _, _ := r.fill()
	r.stop()
	// a point that the archive does not hold: recovery ends before it, which is a failure and never a promotion
	p := r.params(ref, engine.RecoveryTarget{Kind: engine.TargetName, Value: "nosuchpoint", Timeline: 1}, "")
	if err := r.rs.Prepare(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := r.rs.Swap(ctx, p, r.lin.Ref()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rs.StartPaused(ctx, p); err == nil {
		t.Fatal("a restore to a point that is not in the archive went on")
	}
	if _, err := r.rs.Promote(ctx, p); err == nil {
		t.Fatal("a failed restore was promoted")
	}
}

func TestSwapRefusesARunningInstance(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	ref, point, _, _, _, _ := r.fill()
	p := r.params(ref, engine.RecoveryTarget{Kind: engine.TargetName, Value: "rp1", Timeline: 1}, point)
	if err := r.rs.Prepare(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := r.rs.Swap(ctx, p, r.lin.Ref()); !errors.Is(err, restoreinst.ErrNotStopped) {
		t.Fatalf("a swap under a running postmaster must be refused, got %v", err)
	}
	data, _ := r.host.DataDir(1)
	if _, err := os.Stat(data + ".before-restore-7"); err == nil {
		t.Fatal("the directory was renamed under a running instance")
	}
}
