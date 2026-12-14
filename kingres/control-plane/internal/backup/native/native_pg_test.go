// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native_test

import (
	"context"
	"crypto/ecdh"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds/repocredstest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && (os.Args[1] == "push" || os.Args[1] == "fetch") {
		h := &archive.Helper{Stderr: os.Stderr}
		os.Exit(h.Main(context.Background(), os.Args[1:]))
	}
	os.Exit(m.Run())
}

type pgRig struct {
	t       *testing.T
	in      *pgtest.Instance
	eng     *native.Engine
	dataDir string // the "data directory of kingresd": state files and the log of the helper
	repoDir string
	lin     engine.Lineage
	inst    engine.InstanceRef
	sysid   string
	major   int
	// mode is the encryption of the repository (none, shared-key or public-key) and repoID its id; the keys are in the sealed file of this server.
	mode   string
	repoID int64
	// store is the store of the secrets of this server, below the data directory where the helper looks for it.
	store   repocredstest.Store
	private *ecdh.PrivateKey
}

func (r *pgRig) conn() *pgx.Conn { return r.in.Connect(r.t, "postgres") }

func (r *pgRig) setState(state string, abandoned bool) {
	r.t.Helper()
	st := archive.State{Instance: 1, State: state, Repository: archive.RepoRef{Kind: "directory", Path: r.repoDir, RepositoryID: r.repoID, Encryption: r.mode, Refs: r.refs()}, ClusterID: "cluster-test",
		Lineage: r.lin.Ref(), Compression: archive.Gzip, CompressionLvl: 1, DeadlineSeconds: 30, Abandoned: abandoned}
	if err := archive.WriteState(archive.StatePath(r.dataDir, false, 1), st); err != nil {
		r.t.Fatal(err)
	}
	rs := st
	rs.State = archive.StateActive
	if err := archive.WriteState(archive.StatePath(r.dataDir, true, 1), rs); err != nil {
		r.t.Fatal(err)
	}
}

// newRig starts an instance with archiving on through the helper (this test binary) and the WAL summarizer on, in a private repository directory.
func newRig(t *testing.T) *pgRig { return newRigMode(t, engine.EncryptionNone) }

// newRigMode is newRig for a repository with the given encryption: the keys are made here and put in the sealed file of the server, as the switch-on of a repository does.
func newRigMode(t *testing.T, mode string) *pgRig {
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
	r := &pgRig{t: t, in: in, dataDir: filepath.Join(in.Root, "kingresd"), repoDir: filepath.Join(in.Root, "repository"), mode: mode}
	if mode != engine.EncryptionNone {
		r.repoID = 1
	}
	for _, d := range []string{r.dataDir, r.repoDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	c := r.conn()
	var ver int
	var sysid string
	if err := c.QueryRow(ctx, `SELECT current_setting('server_version_num')::int, (SELECT system_identifier::text FROM pg_control_system())`).Scan(&ver, &sysid); err != nil {
		t.Fatal(err)
	}
	r.major, r.sysid = ver/10000, sysid
	r.store = repocredstest.New(t, archive.SecretsDir(r.dataDir))
	r.eng = native.New(native.Options{Helper: exe, DataDir: r.dataDir, BinDir: pgtest.BinDir(), ScratchRoot: filepath.Join(in.Root, "sc"), Creds: r.store.Source()})
	repository := engine.Repository{ID: r.repoID, Name: "main", Kind: "directory", Directory: r.repoDir, AcknowledgePlainDirectory: true, ClusterID: "cluster-test", Encryption: mode, Refs: r.refs()}
	r.putKeys(repository)
	r.lin = engine.Lineage{Repository: repository, GroupID: 0, SystemIdentifier: sysid}
	r.inst = engine.InstanceRef{ID: 1, Role: "primary", BinDir: pgtest.BinDir(), Host: "127.0.0.1", Port: in.Port, User: instance.ServiceRole, Password: engine.Secret(pgtest.Password)}

	if err := r.eng.RepositoryInit(ctx, repository, engine.Identity{ClusterID: "cluster-test"}); err != nil {
		t.Fatal(err)
	}
	r.setState(archive.StateActive, false)
	archiveLine, _ := r.eng.ArchiveCommand(r.inst, r.lin)
	if archiveLine == "" {
		t.Fatal("no archive line")
	}
	// archive_mode needs a restart (P1): the one restart of design 9.3
	for _, kv := range [][2]string{{"archive_mode", "on"}, {"archive_command", archiveLine}, {"summarize_wal", "on"}, {"archive_timeout", "20s"}} {
		if _, err := c.Exec(ctx, fmt.Sprintf("ALTER SYSTEM SET %s = '%s'", kv[0], strings.ReplaceAll(kv[1], "'", "''"))); err != nil {
			t.Fatal(err)
		}
	}
	_ = c.Close(ctx)
	if err := in.Manager.Restart(ctx, 1); err != nil {
		t.Fatalf("restart: %v", err)
	}
	return r
}

func (r *pgRig) opts() engine.BackupOpts {
	return engine.BackupOpts{Fast: true, SwitchWALInterval: 2 * time.Second, EndSegmentDeadline: 90 * time.Second, WorkDir: filepath.Join(r.in.Root, "work")}
}

func (r *pgRig) count(c *pgx.Conn, q string) int {
	r.t.Helper()
	var n int
	if err := c.QueryRow(context.Background(), q).Scan(&n); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (r *pgRig) tool(name string, args ...string) {
	r.t.Helper()
	cmd := exec.Command(filepath.Join(pgtest.BinDir(), name), args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}

// restoreAndCount makes the directories of a backup chain into one data directory with pg_combinebackup, verifies it with pg_verifybackup, recovers it against the
// archive with the restore command of the helper to the end of the backup (recovery_target = immediate), and returns the number of rows of the table t.
func (r *pgRig) restoreAndCount(label string) int {
	r.t.Helper()
	ctx := context.Background()
	work := filepath.Join(r.in.Root, "restore-"+label)
	dirs, err := r.eng.FetchChain(ctx, r.lin, label, filepath.Join(work, "chain"))
	if err != nil {
		r.t.Fatal(err)
	}
	out := filepath.Join(work, "pgdata")
	r.tool("pg_combinebackup", append([]string{"-o", out}, dirs...)...)
	r.tool("pg_verifybackup", "--no-parse-wal", out)
	if err := os.Chmod(out, 0o700); err != nil {
		r.t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(out, "postmaster.pid"))
	exe, _ := os.Executable()
	auto, err := os.OpenFile(filepath.Join(out, "postgresql.auto.conf"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	_, restoreLine := r.eng.ArchiveCommand(r.inst, r.lin)
	if restoreLine == "" || !strings.HasPrefix(restoreLine, exe) {
		r.t.Fatalf("restore line %q", restoreLine)
	}
	fmt.Fprintf(auto, "\nrestore_command = '%s'\nrecovery_target = 'immediate'\nrecovery_target_action = 'promote'\narchive_mode = 'off'\nsummarize_wal = 'off'\n", strings.ReplaceAll(restoreLine, "'", "''"))
	_ = auto.Close()
	if err := os.WriteFile(filepath.Join(out, "recovery.signal"), nil, 0o600); err != nil {
		r.t.Fatal(err)
	}
	port := pgtest.FreePort(r.t)
	log := filepath.Join(work, "pg.log")
	// TCP only: the path of a socket in the root of a test run can pass the 107 bytes a socket path may have
	opts := fmt.Sprintf("-p %d -c listen_addresses=127.0.0.1 -c unix_socket_directories=", port)
	cmd := exec.Command(filepath.Join(pgtest.BinDir(), "pg_ctl"), "-D", out, "-l", log, "-o", opts, "-w", "-t", "120", "start")
	if b, err := cmd.CombinedOutput(); err != nil {
		lb, _ := os.ReadFile(log)
		// once the instance is up it logs through its logging collector: its own files say why it stopped
		files, _ := filepath.Glob(filepath.Join(out, "log", "*"))
		for _, f := range files {
			fb, _ := os.ReadFile(f)
			lb = append(lb, fb...)
		}
		r.t.Fatalf("starting the restored instance: %v\n%s\n%s", err, b, lb)
	}
	defer func() {
		_ = exec.Command(filepath.Join(pgtest.BinDir(), "pg_ctl"), "-D", out, "-m", "immediate", "-w", "stop").Run()
	}()
	dsn, _ := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(port)}, pgconninfo.Pair{Key: "dbname", Value: "postgres"},
		pgconninfo.Pair{Key: "user", Value: instance.ServiceRole}, pgconninfo.Pair{Key: "password", Value: pgtest.Password}, pgconninfo.Pair{Key: "sslmode", Value: "disable"})
	deadline := time.Now().Add(60 * time.Second)
	for {
		c, err := pgx.Connect(ctx, dsn)
		if err == nil {
			defer c.Close(ctx)
			// wait until the recovery has ended and the instance accepts writes
			for time.Now().Before(deadline) {
				var rec bool
				if c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&rec) == nil && !rec {
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			return r.count(c, `SELECT count(*) FROM t`)
		}
		if time.Now().After(deadline) {
			lb, _ := os.ReadFile(log)
			r.t.Fatalf("connecting to the restored instance: %v\n%s", err, lb)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// The whole line of the foundations on one server and a local repository: probe, a failed backup that leaves nothing, a full backup, an incremental one, the chain
// combined and recovered from the repository's archive, on the major of KINGRES_PG_BIN.
func TestFullAndIncrementalBackupToADirectory(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	c := r.conn()
	t.Logf("PostgreSQL %d, system identifier %s", r.major, r.sysid)

	if _, err := c.Exec(ctx, `CREATE TABLE t (id int PRIMARY KEY, v text)`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO t SELECT g, repeat('x', 50) FROM generate_series(1, 50000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `CHECKPOINT`); err != nil {
		t.Fatal(err)
	}

	t.Run("probe", func(t *testing.T) {
		res, err := r.eng.RepositoryProbe(ctx, r.lin.Repository, repo.ProbeOptions{Server: "s1", ThroughputBytes: 4 << 20})
		if err != nil || !res.OK {
			t.Fatalf("%+v %v", res, err)
		}
	})

	t.Run("a backup whose end segment never arrives fails with wal_missing and leaves nothing", func(t *testing.T) {
		// the helper refuses every segment (the state off without an abandon): PostgreSQL waits for the archive for ever, and the backup does not
		r.setState(archive.StateOff, false)
		o := r.opts()
		o.SwitchWALInterval, o.EndSegmentDeadline = time.Second, 6*time.Second
		start := time.Now()
		_, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Full, o)
		var ee *engine.Error
		if !errors.As(err, &ee) || ee.Code != engine.CodeWALMissing {
			t.Fatalf("expected wal_missing, got %v", err)
		}
		if d := time.Since(start); d > time.Minute {
			t.Fatalf("the backup waited %s", d)
		}
		st, _ := r.eng.Store(r.lin.Repository)
		done, partial, _ := repo.ListBackups(ctx, st, r.lin.Ref())
		kids, _ := st.Children(ctx, repo.BackupLineagePrefix(r.lin.Ref()))
		if len(done) != 0 || len(partial) != 0 || len(kids) != 0 {
			t.Fatalf("the failed backup left %v %v %v", done, partial, kids)
		}
		r.setState(archive.StateActive, false)
	})

	var full, inc engine.BackupRef
	t.Run("full backup", func(t *testing.T) {
		var progress []string
		o := r.opts()
		o.Progress = func(p engine.Progress) { progress = append(progress, p.Phase) }
		var err error
		full, err = r.eng.Backup(ctx, r.inst, r.lin, engine.Full, o)
		if err != nil {
			t.Fatal(err)
		}
		recs, err := r.eng.List(ctx, r.lin)
		if err != nil || len(recs) != 1 || recs[0].Label != full.Label || recs[0].Kind != "full" || recs[0].PGMajor != r.major {
			t.Fatalf("%+v %v", recs, err)
		}
		rec := recs[0]
		if rec.Files < 100 || rec.SizeBytes < 5<<20 || len(rec.WALRanges) == 0 || rec.ManifestSHA256 == "" || rec.WALSegmentSize != 16<<20 || rec.SourceRole != "primary" {
			t.Fatalf("%+v", rec)
		}
		if !strings.HasSuffix(full.Label, "-F") || len(progress) == 0 {
			t.Fatalf("%s %v", full.Label, progress)
		}
		// the backup is complete only because its WAL is in the repository (design 10.2)
		st, _ := r.eng.Store(r.lin.Repository)
		need, err := repo.RequiredSegments(rec.WALRanges, uint64(rec.WALSegmentSize))
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range need {
			if ok, err := repo.HasWAL(ctx, st, r.lin.Ref(), n); err != nil || !ok {
				t.Fatalf("the segment %s of a complete backup is not in the archive: %v", n, err)
			}
		}
		as, err := r.eng.ArchiveStatus(ctx, r.lin)
		if err != nil || as.HasGap || len(as.Timelines) != 1 || as.LastArchived == "" {
			t.Fatalf("%+v %v", as, err)
		}
		if objs, _ := st.List(ctx, repo.CatalogDir); len(objs) != 1 {
			t.Fatalf("catalogue objects: %v", objs)
		}
	})

	t.Run("incremental backup", func(t *testing.T) {
		if _, err := c.Exec(ctx, `INSERT INTO t SELECT g, repeat('y', 50) FROM generate_series(50001, 100000) g`); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(ctx, `UPDATE t SET v = 'changed' WHERE id <= 1000`); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond) // the label has a second's resolution
		var err error
		inc, err = r.eng.Backup(ctx, r.inst, r.lin, engine.Incremental, r.opts())
		if err != nil {
			t.Fatal(err)
		}
		recs, _ := r.eng.List(ctx, r.lin)
		if len(recs) != 2 || recs[1].Kind != "incremental" || recs[1].ParentLabel != full.Label || !strings.HasSuffix(recs[1].Label, "-I") {
			t.Fatalf("%+v", recs)
		}
		if recs[1].StoredBytes >= recs[0].StoredBytes/2 {
			t.Fatalf("the incremental backup is %d bytes against %d of the full one: the changed blocks were not found", recs[1].StoredBytes, recs[0].StoredBytes)
		}
		st, _ := r.eng.Store(r.lin.Repository)
		objs, _ := st.List(ctx, repo.BackupPrefix(r.lin.Ref(), inc.Label)+repo.BackupDataDir)
		n := 0
		for _, o := range objs {
			if strings.Contains(filepath.Base(o.Key), "INCREMENTAL.") {
				n++
			}
		}
		if n == 0 {
			t.Fatal("no INCREMENTAL. file in the incremental backup")
		}
		t.Logf("full %d bytes in %d files, incremental %d bytes in %d files (%d incremental files)", recs[0].StoredBytes, recs[0].Files, recs[1].StoredBytes, recs[1].Files, n)
	})

	t.Run("the chain is restored from the repository and its archive", func(t *testing.T) {
		if got := r.restoreAndCount(full.Label); got != 50000 {
			t.Fatalf("the full backup restored with %d rows, want 50000", got)
		}
		if got := r.restoreAndCount(inc.Label); got != 100000 {
			t.Fatalf("the chain restored with %d rows, want 100000", got)
		}
	})

	t.Run("an incremental backup that cannot be made falls back to a full one when asked, and says why", func(t *testing.T) {
		if _, err := c.Exec(ctx, `ALTER SYSTEM SET summarize_wal = off`); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(ctx, `SELECT pg_reload_conf()`); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(20 * time.Second)
		for r.count(c, `SELECT count(*) FROM pg_settings WHERE name = 'summarize_wal' AND setting = 'off'`) == 0 && time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
		}
		time.Sleep(1100 * time.Millisecond)
		_, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Incremental, r.opts())
		var ee *engine.Error
		if !errors.As(err, &ee) || ee.Code != engine.CodeIncrementalFailed {
			t.Fatalf("an incremental backup without the summarizer: %v", err)
		}
		o := r.opts()
		o.FallbackToFull = true
		time.Sleep(1100 * time.Millisecond)
		ref, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Incremental, o)
		if err != nil {
			t.Fatal(err)
		}
		recs, _ := r.eng.List(ctx, r.lin)
		last := recs[len(recs)-1]
		if last.Label != ref.Label || last.Kind != "full" || last.ParentLabel != "" || !strings.Contains(last.FallbackReason, "summarize_wal") {
			t.Fatalf("%+v", last)
		}
	})
}

func TestBackupRefusals(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	t.Run("an incremental backup is taken from the primary only", func(t *testing.T) {
		in := r.inst
		in.Role = "standby"
		var ee *engine.Error
		if _, err := r.eng.Backup(ctx, in, r.lin, engine.Incremental, r.opts()); !errors.As(err, &ee) || ee.Code != native.CodeIncrementalNeedsPrimary {
			t.Fatalf("%v", err)
		}
	})
	t.Run("an incremental backup needs a parent", func(t *testing.T) {
		var ee *engine.Error
		if _, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Incremental, r.opts()); !errors.As(err, &ee) || ee.Code != engine.CodeNoParent {
			t.Fatalf("%v", err)
		}
	})
	t.Run("another system identifier is another lineage (R5)", func(t *testing.T) {
		bad := r.lin
		bad.SystemIdentifier = "1234567890"
		var ee *engine.Error
		if _, err := r.eng.Backup(ctx, r.inst, bad, engine.Full, r.opts()); !errors.As(err, &ee) || ee.Code != engine.CodeLineageMismatch {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a repository of another cluster is refused", func(t *testing.T) {
		other := r.lin
		other.Repository.ClusterID = "someone-else"
		if _, err := r.eng.Backup(ctx, r.inst, other, engine.Full, r.opts()); !errors.Is(err, repo.ErrBelongsToAnotherCluster) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a repository without an identity file is not a repository", func(t *testing.T) {
		empty := r.lin
		empty.Repository.Directory = filepath.Join(r.in.Root, "empty")
		_ = os.MkdirAll(empty.Repository.Directory, 0o700)
		var ee *engine.Error
		if _, err := r.eng.Backup(ctx, r.inst, empty, engine.Full, r.opts()); !errors.As(err, &ee) || ee.Code != engine.CodeRepositoryNotReady {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a wrong password is an error and never prints the password", func(t *testing.T) {
		in := r.inst
		in.Password = "wrong-password-canary"
		_, err := r.eng.Backup(ctx, in, r.lin, engine.Full, r.opts())
		if err == nil || strings.Contains(err.Error(), "wrong-password-canary") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a repository that is encrypted is not opened by a server that holds no key", func(t *testing.T) {
		enc := r.lin
		enc.Repository.Encryption = engine.EncryptionSharedKey
		enc.Repository.ID = 77
		if _, err := r.eng.Backup(ctx, r.inst, enc, engine.Full, r.opts()); !errors.Is(err, repocreds.ErrMissing) {
			t.Fatalf("%v", err)
		}
		enc.Repository.Encryption = "rot13"
		if err := r.eng.RepositoryInit(ctx, enc.Repository, engine.Identity{ClusterID: "cluster-test"}); !errors.Is(err, engine.ErrEncryptionUnsupported) {
			t.Fatalf("%v", err)
		}
	})
}

// Issue 73: an instance that was promoted before archiving was on has its timeline history file in pg_wal only. The backup puts it in the archive, once, so that a
// restore on that timeline can be planned.
func TestBackupPushesTheHistoryFilesOfTheInstance(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	c := r.conn()
	var dir string
	if err := c.QueryRow(ctx, `SHOW data_directory`).Scan(&dir); err != nil {
		t.Fatal(err)
	}
	const name = "00000002.history"
	body := "1\t0/3000000\tno recovery target specified\n"
	if err := os.WriteFile(filepath.Join(dir, "pg_wal", name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := r.eng.Store(r.lin.Repository)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := repo.HasWAL(ctx, st, r.lin.Ref(), name); ok {
		t.Fatal("the history file is in the archive before the backup")
	}
	if _, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Full, r.opts()); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.HasWAL(ctx, st, r.lin.Ref(), name); err != nil || !ok {
		t.Fatalf("the history file is not in the archive after the backup: %v %v", ok, err)
	}
	as, err := r.eng.ArchiveStatus(ctx, r.lin)
	if err != nil {
		t.Fatal(err)
	}
	_ = as
	// a second backup leaves it as it is
	if _, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Full, r.opts()); err != nil {
		t.Fatal(err)
	}
}
