// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package enable_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// This test binary is also the helper that the archiver calls (the packaged helper is a later step).
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && (os.Args[1] == "push" || os.Args[1] == "fetch") {
		os.Exit((&archive.Helper{Stderr: os.Stderr}).Main(context.Background(), os.Args[1:]))
	}
	os.Exit(m.Run())
}

type rig struct {
	t        *testing.T
	in       *pgtest.Instance
	cfg      enable.Config
	lin      repo.Lineage
	conf     string
	hba      string
	repoDir  string
	instance enable.Instance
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
	in := pgtest.Start(t, nil)
	r := &rig{t: t, in: in, conf: filepath.Join(in.Root, "1", "pgdata", "kingres-managed.conf"), hba: filepath.Join(in.Root, "1", "pgdata", "pg_hba.conf"), repoDir: filepath.Join(in.Root, "repository")}
	dataDir := filepath.Join(in.Root, "kingresd")
	for _, d := range []string{r.repoDir, dataDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var sysid string
	if err := in.Connect(t, "postgres").QueryRow(context.Background(), `SELECT system_identifier::text FROM pg_control_system()`).Scan(&sysid); err != nil {
		t.Fatal(err)
	}
	r.lin = repo.Lineage{GroupID: 0, SystemIdentifier: sysid}
	d, err := repo.NewDirStore(r.repoDir, repo.DirOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Adopt(context.Background(), d, "cluster-test", ""); err != nil {
		t.Fatal(err)
	}
	st := settings.Defaults()
	st.Archive.TimeoutSeconds = 30
	r.cfg = enable.Config{Helper: exe, DataDir: dataDir, Repository: archive.RepoRef{Kind: "directory", Path: r.repoDir}, ClusterID: "cluster-test", Settings: st}
	r.instance = enable.Instance{ID: 1, Primary: true, Lineage: r.lin}
	return r
}

func (r *rig) read(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func (r *rig) pending(ctx context.Context, id int) (bool, error) {
	var p bool
	err := r.in.Connect(r.t, "postgres").QueryRow(ctx, `SELECT pending_restart FROM pg_settings WHERE name = 'archive_mode'`).Scan(&p)
	return p, err
}

func (r *rig) setting(name string) string {
	var v string
	if err := r.in.Connect(r.t, "postgres").QueryRow(context.Background(), `SELECT setting FROM pg_settings WHERE name = $1`, name).Scan(&v); err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *rig) startTime() time.Time {
	var ts time.Time
	if err := r.in.Connect(r.t, "postgres").QueryRow(context.Background(), `SELECT pg_postmaster_start_time()`).Scan(&ts); err != nil {
		r.t.Fatal(err)
	}
	return ts
}

// R1, R2 and the line of 9.1 to 9.3 on a real instance: off leaves nothing; on writes the block and the rule and reloads, takes archive_mode as pending and
// restarts nothing; the restart an administrator takes starts the archive, which then works through the helper and the replication rule.
func TestEnableAndDisableOnARealInstance(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	m := r.in.Manager

	// R1: a cluster that never switched it on has no line of the feature anywhere
	if c := r.read(r.conf); strings.Contains(c, "archive_") || strings.Contains(c, "summarize_wal") {
		t.Fatalf("the managed file of a cluster without backup has archive lines:\n%s", c)
	}
	if strings.Contains(r.read(r.hba), "local   replication") {
		t.Fatal("a replication rule of the service role is there while the feature is off")
	}
	before := r.startTime()

	// a zstd archive is refused before anything is written
	bad := r.cfg
	bad.Settings.Archive.Compression = "zstd"
	if _, err := enable.Enable(ctx, m, bad, []enable.Instance{r.instance}, nil); !errors.Is(err, archive.ErrCompressionUnsupported) {
		t.Fatalf("zstd: %v", err)
	}
	if _, err := os.Stat(archive.StatePath(r.cfg.DataDir, false, 1)); err == nil {
		t.Fatal("a refused switch-on wrote a state file")
	}

	res, err := enable.Enable(ctx, m, r.cfg, []enable.Instance{r.instance}, r.pending)
	if err != nil || len(res) != 1 || !res[0].Reloaded || !res[0].RestartPending {
		t.Fatalf("%+v %v", res, err)
	}
	conf := r.read(r.conf)
	for _, want := range []string{"archive_mode = 'always'", "push --instance 1 --data-dir " + r.cfg.DataDir + " %p'", "archive_timeout = '30s'", "summarize_wal = 'on'", "wal_summary_keep_time = '14d'"} {
		if !strings.Contains(conf, want) {
			t.Errorf("missing %q:\n%s", want, conf)
		}
	}
	if !strings.Contains(r.read(r.hba), "local   replication  kingresd  scram-sha-256") {
		t.Fatalf("no replication rule:\n%s", r.read(r.hba))
	}
	if st, err := archive.ReadState(archive.StatePath(r.cfg.DataDir, false, 1)); err != nil || st.State != archive.StateActive || st.Compression != "gzip" {
		t.Fatalf("%+v %v", st, err)
	}
	// the reload applied what a reload can: the timeout and the summarizer; archive_mode waits for the restart, and nothing restarted by itself (R2)
	if got := r.setting("archive_timeout"); got != "30" {
		t.Errorf("archive_timeout is %s", got)
	}
	if got := r.setting("summarize_wal"); got != "on" {
		t.Errorf("summarize_wal is %s", got)
	}
	if got := r.setting("archive_mode"); got != "off" {
		t.Errorf("archive_mode is %s before the restart", got)
	}
	if !r.startTime().Equal(before) {
		t.Fatal("the instance was restarted by the switch-on")
	}
	// the writer of the access rules that every other change uses keeps the rule while the block is set
	if err := m.WriteHBA(1, nil, false); err != nil {
		t.Fatal(err)
	}
	if strings.Count(r.read(r.hba), "local   replication") != 1 {
		t.Fatalf("WriteHBA dropped or doubled the replication rule: %s", r.read(r.hba))
	}
	// a repeated switch-on is the same
	if _, err := enable.Enable(ctx, m, r.cfg, []enable.Instance{r.instance}, r.pending); err != nil {
		t.Fatal(err)
	}
	if strings.Count(r.read(r.hba), "local   replication") != 1 || strings.Count(r.read(r.conf), "archive_command") != 1 {
		t.Fatal("a repeated switch-on changed the files")
	}

	// the restart that an administrator takes
	if err := m.Restart(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := r.setting("archive_mode"); got != "always" {
		t.Fatalf("archive_mode is %s after the restart", got)
	}
	// the archive works: a segment switched on the primary reaches the repository through the helper
	c := r.in.Connect(t, "postgres")
	if _, err := c.Exec(ctx, `CREATE TABLE t AS SELECT g FROM generate_series(1, 1000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `SELECT pg_switch_wal()`); err != nil {
		t.Fatal(err)
	}
	d, _ := repo.NewDirStore(r.repoDir, repo.DirOptions{})
	deadline := time.Now().Add(90 * time.Second)
	for {
		tls, err := repo.InspectArchive(ctx, d, r.lin, 16<<20)
		if err == nil && len(tls) > 0 && tls[0].Count > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no segment reached the repository: %v %v", tls, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	// and the replication rule lets the service role take a base backup over the private socket (T14)
	sock, _ := m.SocketDir(1)
	out := filepath.Join(r.in.Root, "basebackup")
	cmd := exec.Command(filepath.Join(pgtest.BinDir(), "pg_basebackup"), "-h", sock, "-p", fmt.Sprint(r.in.Port), "-U", "kingresd", "-D", out, "-X", "fetch", "--checkpoint=fast", "-w")
	cmd.Env = append(os.Environ(), "PGPASSWORD="+pgtest.Password)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pg_basebackup over the socket: %v\n%s", err, b)
	}

	// switch-off (design 9.6): the state is off and abandoned, the neutral values are reloaded at once, the replication rule goes, and the file says archive_mode off, so a restart is pending, and the block goes with that restart
	if _, err := enable.Disable(ctx, m, r.cfg.DataDir, []enable.Instance{r.instance}); err != nil {
		t.Fatal(err)
	}
	st, err := archive.ReadState(archive.StatePath(r.cfg.DataDir, false, 1))
	if err != nil || st.State != archive.StateOff || !st.Abandoned {
		t.Fatalf("%+v %v", st, err)
	}
	conf = r.read(r.conf)
	if !strings.Contains(conf, "archive_mode = 'off'") || strings.Contains(conf, "archive_mode = 'always'") || !strings.Contains(conf, "archive_command") {
		t.Fatalf("the file after the switch-off must say archive_mode off (a restart is then pending) and still name the helper for the running instance:\n%s", conf)
	}
	if !strings.Contains(conf, "archive_timeout = '0s'") || !strings.Contains(conf, "summarize_wal = 'off'") {
		t.Fatalf("the neutral values are not written:\n%s", conf)
	}
	if strings.Contains(r.read(r.hba), "local   replication") {
		t.Fatal("the replication rule is still there after the switch-off")
	}
	if err := m.WriteHBA(1, nil, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.read(r.hba), "local   replication") {
		t.Fatal("WriteHBA brought the replication rule back after the switch-off")
	}
	if got := r.setting("archive_timeout"); got != "0" {
		t.Errorf("archive_timeout is %s after the switch-off", got)
	}
	if got := r.setting("summarize_wal"); got != "off" {
		t.Errorf("summarize_wal is %s after the switch-off", got)
	}
	// the helper now drops what PostgreSQL still hands it, and counts it
	src := filepath.Join(t.TempDir(), "000000010000000000000099")
	_ = os.WriteFile(src, []byte("x"), 0o600)
	if code := (&archive.Helper{DataDir: r.cfg.DataDir}).Push(ctx, 1, src); code != 0 {
		t.Fatalf("a segment after the switch-off: exit %d", code)
	}
	if n, _ := archive.ReadDropped(r.cfg.DataDir, 1); n < 1 {
		t.Fatalf("dropped %d", n)
	}
	// after the restart that removes the block, archive_mode is off again
	if err := enable.RemoveBlock(ctx, m, 1); err != nil {
		t.Fatal(err)
	}
	if err := m.Restart(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := r.setting("archive_mode"); got != "off" {
		t.Fatalf("archive_mode is %s after the block was removed and the instance restarted", got)
	}
	if c := r.read(r.conf); strings.Contains(c, "archive_") {
		t.Fatalf("archive lines are left:\n%s", c)
	}
}

// Design 9.1a: an instance that is not the primary is rendered with the summarizer off.
func TestTheSummarizerIsOffWhereTheInstanceIsNotThePrimary(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.instance.Primary = false
	if _, err := enable.Enable(ctx, r.in.Manager, r.cfg, []enable.Instance{r.instance}, nil); err != nil {
		t.Fatal(err)
	}
	if c := r.read(r.conf); !strings.Contains(c, "summarize_wal = 'off'") || strings.Contains(c, "summarize_wal = 'on'") {
		t.Fatalf("%s", c)
	}
	if got := r.setting("summarize_wal"); got != "off" {
		t.Fatalf("summarize_wal is %s", got)
	}
}

// The writers test (design step 6): writers of different fields of the managed settings at the same time lose nothing, because every one of them takes the same lock.
func TestWritersOfTheManagedSettingsLoseNothing(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	m := r.in.Manager
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 8; i++ {
		wg.Add(3)
		go func() { // the backup switch-on
			defer wg.Done()
			if _, err := enable.Enable(ctx, m, r.cfg, []enable.Instance{r.instance}, nil); err != nil {
				errs <- err
			}
		}()
		go func() { // a writer of the memory field
			defer wg.Done()
			errs <- m.UpdateManaged(ctx, 1, func(s *instance.ManagedSettings) error { s.MemoryMegabytes = 2048; return nil })
		}()
		go func() { // a writer of an Extra setting
			defer wg.Done()
			errs <- m.UpdateManaged(ctx, 1, func(s *instance.ManagedSettings) error {
				if s.Extra == nil {
					s.Extra = map[string]string{}
				}
				s.Extra["work_mem"] = "8MB"
				return nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := m.Settings(1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Backup == nil || s.MemoryMegabytes != 2048 || s.Extra["work_mem"] != "8MB" {
		t.Fatalf("a concurrent writer lost a field: backup %v memory %d extra %v", s.Backup, s.MemoryMegabytes, s.Extra)
	}
	// and the file on disk has the three of them in it
	conf := r.read(r.conf)
	if !strings.Contains(conf, "archive_command") || !strings.Contains(conf, "work_mem") || !strings.Contains(conf, "shared_buffers") {
		t.Fatalf("%s", conf)
	}
}

// Design 9.3: an instance that is made after the switch-on is staged from the file of the server, by the step before its start, and starts with archive_mode on at its
// first start (no restart is offered for it). A repeated start writes nothing twice, an abandoned instance stays abandoned, and after a switch-off a new instance starts
// without an archive.
func TestAnInstanceMadeAfterTheSwitchOnStartsWithItsArchive(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	m := r.in.Manager
	dataDir := r.cfg.DataDir
	statePath := archive.StatePath(dataDir, false, 1)
	hook := func(ctx context.Context, id int) error {
		_, err := enable.Provision(ctx, m, dataDir, enable.Instance{ID: id, Primary: true, Lineage: r.lin})
		return err
	}

	// no file of the switch-on: nothing is staged, the instance starts as it is
	m.SetBeforeStart(hook)
	if err := m.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(statePath); err == nil {
		t.Fatal("an instance was staged by a server that is switched off")
	}
	if strings.Contains(r.read(r.conf), "archive_") {
		t.Fatalf("archive lines without a switch-on:\n%s", r.read(r.conf))
	}

	// the switch-on of a server that has no instance to stage writes the file and nothing else
	if res, err := enable.Enable(ctx, m, r.cfg, nil, nil); err != nil || len(res) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(statePath); err == nil {
		t.Fatal("the switch-on staged an instance that it was not given")
	}
	if cfg, err := enable.ReadServerConfig(dataDir); err != nil || cfg.ClusterID != "cluster-test" || cfg.Helper != r.cfg.Helper || cfg.Repository.Path != r.repoDir {
		t.Fatalf("%+v %v", cfg, err)
	}

	// the first start of the instance that was made after it
	if err := m.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx, 1); err != nil {
		t.Fatal(err)
	}
	st, err := archive.ReadState(statePath)
	if err != nil || st.State != archive.StateActive || st.Lineage != r.lin || st.ClusterID != "cluster-test" {
		t.Fatalf("%+v %v", st, err)
	}
	conf := r.read(r.conf)
	if !strings.Contains(conf, "archive_mode = 'always'") || !strings.Contains(conf, "summarize_wal = 'on'") || !strings.Contains(r.read(r.hba), "local   replication  kingresd") {
		t.Fatalf("no block at the first start:\n%s", conf)
	}
	if got := r.setting("archive_mode"); got != "always" {
		t.Fatalf("archive_mode is %s: the first start did not take the block", got)
	}
	c := r.in.Connect(t, "postgres")
	if _, err := c.Exec(ctx, `CREATE TABLE t AS SELECT g FROM generate_series(1, 1000) g; SELECT pg_switch_wal()`); err != nil {
		t.Fatal(err)
	}
	d, _ := repo.NewDirStore(r.repoDir, repo.DirOptions{})
	for deadline := time.Now().Add(90 * time.Second); ; {
		tls, err := repo.InspectArchive(ctx, d, r.lin, 16<<20)
		if err == nil && len(tls) > 0 && tls[0].Count > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no segment reached the repository: %v %v", tls, err)
		}
		time.Sleep(500 * time.Millisecond)
	}

	// a repeated start writes nothing twice
	if err := m.Restart(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if strings.Count(r.read(r.conf), "archive_command") != 1 || strings.Count(r.read(r.hba), "local   replication") != 1 {
		t.Fatal("a repeated start doubled the block or the rule")
	}

	// an abandoned instance stays abandoned: the state file says off and no start stages it again
	st.State, st.Abandoned = archive.StateOff, true
	if err := archive.WriteState(statePath, st); err != nil {
		t.Fatal(err)
	}
	// the journal line is what tells an abandon from what a switch-off left behind
	if err := abandon.Append(dataDir, abandon.Entry{Instance: 1, Kind: abandon.KindArchive, At: time.Now(), Lineage: st.Lineage}); err != nil {
		t.Fatal(err)
	}
	if err := m.Restart(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := archive.ReadState(statePath); got.State != archive.StateOff {
		t.Fatalf("an abandoned instance was staged again: %+v", got)
	}

	// after the switch-off an instance that is made later starts without an archive
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := enable.RemoveBlock(ctx, m, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := enable.Disable(ctx, m, dataDir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(enable.ConfigPath(dataDir)); err == nil {
		t.Fatal("the switch-off left the file of the server")
	}
	if err := m.Restart(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(statePath); err == nil {
		t.Fatal("an instance was staged after the switch-off")
	}
	if got := r.setting("archive_mode"); got != "off" {
		t.Fatalf("archive_mode is %s after the switch-off", got)
	}

	// a failure of the step refuses the start: an instance is never started half staged
	m.SetBeforeStart(func(context.Context, int) error { return errors.New("the group is not known") })
	if err := m.Restart(ctx, 1); err == nil || !strings.Contains(err.Error(), "the group is not known") {
		t.Fatalf("a failing step did not refuse the start: %v", err)
	}
	m.SetBeforeStart(nil)
	if err := m.Start(ctx, 1); err != nil {
		t.Fatal(err)
	}
}
