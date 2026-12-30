// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package standby

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// walRig is an agent over real PostgreSQL programs: directory 1 is its own, the other server of the group is a plain
// data directory next to it. Segments are of 1 MB.
type walRig struct {
	t               *testing.T
	bin, root       string
	a               *Agent
	m               *instance.Manager
	data, other     string
	port, otherPort int
	e               Entry
}

const walSlot = "kingres_standby_12"

func newWALRig(t *testing.T) *walRig {
	t.Helper()
	bin := os.Getenv("KINGRES_PG_BIN")
	if bin == "" {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	root, err := os.MkdirTemp(os.Getenv("KINGRES_TEST_ROOT"), "kwg-")
	if err != nil {
		t.Fatal(err)
	}
	svc, err := cluster.New(cluster.Config{DataDir: root, BinDir: bin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewAgent(&Agent{Svc: svc, Self: "s1", DataDir: root})
	if err != nil {
		t.Fatal(err)
	}
	r := &walRig{t: t, bin: bin, root: root, a: a, m: svc.Manager(), other: filepath.Join(root, "other"), port: pgtest.FreePort(t), otherPort: pgtest.FreePort(t)}
	r.data, _ = r.m.DataDir(1)
	t.Cleanup(func() {
		for _, d := range []string{r.data, r.other} {
			_ = exec.Command(filepath.Join(bin, "pg_ctl"), "stop", "-D", d, "-m", "immediate").Run() //nolint:gosec // test programs
		}
		_ = os.RemoveAll(root)
	})
	dir, _ := r.m.Dir(1)
	sock, _ := r.m.SocketDir(1)
	for _, d := range []string{dir, sock, filepath.Join(root, "s")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mk, _ := json.Marshal(instance.Marker{NodeID: 1, Port: r.port, CreatedAt: time.Now(), Magic: "kingresd-instance-v1"})
	r.write(filepath.Join(dir, instance.MarkerName), string(mk))
	r.e = Entry{ID: 12, Group: 1, Server: "s1", PrimaryServer: "s2", PrimaryPort: r.otherPort, Port: r.port, Generation: 1, InstanceID: 1}
	a.Conninfo = func(_ string, port int, app, db string) (string, error) {
		s := fmt.Sprintf("host=127.0.0.1 port=%d user=%s application_name=%s", port, instance.ServiceRole, app)
		if db != "" {
			s += " dbname=" + db
		}
		return s, nil
	}
	a.PrimaryConn = func(ctx context.Context, _ Entry) (*pgx.Conn, error) { return r.connect(ctx, r.otherPort) }
	a.EnsureSlot = func(ctx context.Context, _ Entry, slot string) error {
		return r.exec(r.otherPort, "SELECT pg_create_physical_replication_slot('"+slot+"', true) WHERE NOT EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = '"+slot+"')")
	}
	a.DropSlot = func(_ context.Context, _ Entry, slot string) error {
		return r.exec(r.otherPort, "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = '"+slot+"'")
	}
	a.MovingSource = func(context.Context, Entry) error { return nil }
	a.PrimaryFacts = func(context.Context, Entry) (PrimaryFacts, error) {
		return PrimaryFacts{Timeline: 2, Settings: map[string]int64{"max_connections": 100, "max_worker_processes": 8, "max_wal_senders": 10, "max_prepared_transactions": 0, "max_locks_per_transaction": 64}}, nil
	}
	a.FormerPrimary = func(int32) error { return nil }
	a.BecameStandby = func(int32, int) {}
	a.Log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	return r
}

func (r *walRig) write(path, content string) {
	r.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *walRig) run(name string, args ...string) {
	r.t.Helper()
	out, err := exec.Command(filepath.Join(r.bin, name), args...).CombinedOutput() //nolint:gosec // test programs
	if err != nil {
		r.t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}

func (r *walRig) connect(ctx context.Context, port int) (*pgx.Conn, error) {
	return pgx.Connect(ctx, fmt.Sprintf("host=127.0.0.1 port=%d user=%s dbname=postgres sslmode=disable", port, instance.ServiceRole))
}

func (r *walRig) exec(port int, sql ...string) error {
	ctx := context.Background()
	c, err := r.connect(ctx, port)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(ctx) }()
	for _, s := range sql {
		if _, err := c.Exec(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}

func (r *walRig) must(port int, sql ...string) {
	r.t.Helper()
	if err := r.exec(port, sql...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *walRig) one(port int, sql string) string {
	r.t.Helper()
	ctx := context.Background()
	c, err := r.connect(ctx, port)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	var s string
	if err := c.QueryRow(ctx, sql).Scan(&s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

// wait polls until sql on port answers want.
func (r *walRig) wait(port int, sql, want string) {
	r.t.Helper()
	ctx := context.Background()
	var got string
	var err error
	for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		var c *pgx.Conn
		if c, err = r.connect(ctx, port); err != nil {
			continue
		}
		err = c.QueryRow(ctx, sql).Scan(&got)
		_ = c.Close(ctx)
		if err == nil && got == want {
			return
		}
	}
	r.t.Fatalf("%s: %q %v, want %q", sql, got, err, want)
}

func (r *walRig) initdb(data string) {
	r.run("initdb", "-D", data, "-U", instance.ServiceRole, "-A", "trust", "--wal-segsize=1", "--no-sync")
	f, err := os.OpenFile(filepath.Join(data, "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	_, err = f.WriteString("\nlisten_addresses = '127.0.0.1'\nmin_wal_size = '2MB'\nmax_wal_size = '32MB'\nwal_keep_size = 0\nfsync = off\nwal_log_hints = on\ninclude_if_exists = 'kingres-managed.conf'\n")
	if cerr := f.Close(); err != nil || cerr != nil {
		r.t.Fatal(err, cerr)
	}
}

func (r *walRig) startOther() {
	r.run("pg_ctl", "start", "-w", "-D", r.other, "-l", r.other+".log", "-o", fmt.Sprintf("-p %d -k %s -c wal_keep_size=0 -c port=%d", r.otherPort, filepath.Join(r.root, "s"), r.otherPort))
}

// own writes what makes directory 1 the instance of the agent.
func (r *walRig) own(role string, extra map[string]string) {
	r.t.Helper()
	sock, _ := r.m.SocketDir(1)
	if err := r.m.WriteRole(1, instance.Role{Group: 1, Role: role, Origin: map[string]string{instance.RolePrimary: instance.OriginOwn, instance.RoleStandby: instance.OriginCopy}[role]}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.m.WriteManaged(1, instance.ManagedSettings{Port: r.port, SocketDir: sock, Extra: extra}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *walRig) stuck() bool {
	return r.a.notConsistent(context.Background(), 1)
}

func pidOf(t *testing.T, data string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(data, "postmaster.pid"))
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(b), "\n")
	return first
}

// startupProcess is the process of the postmaster of data that replays the WAL.
func startupProcess(t *testing.T, data string) int {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		b, err := os.ReadFile(filepath.Join(data, "postmaster.pid"))
		if err != nil {
			continue
		}
		parent, _, _ := strings.Cut(string(b), "\n")
		kids, err := os.ReadFile("/proc/" + parent + "/task/" + parent + "/children")
		if err != nil {
			continue
		}
		for _, kid := range strings.Fields(string(kids)) {
			line, err := os.ReadFile("/proc/" + kid + "/cmdline")
			if err == nil && strings.Contains(string(line), "startup") {
				pid, _ := strconv.Atoi(kid)
				return pid
			}
		}
	}
	t.Fatal("no startup process")
	return 0
}

// A healthy standby that was killed hard and replays its own WAL answers 57P03, and its primary has removed the segment
// the replay starts from. No call of the leader may replace it, and it becomes consistent.
func TestRealAStandbyThatReplaysAfterACrashIsNotReplaced(t *testing.T) {
	r := newWALRig(t)
	ctx := context.Background()
	r.initdb(r.other)
	r.startOther()
	r.must(r.otherPort, "SELECT pg_create_physical_replication_slot('"+walSlot+"', true)")
	r.run("pg_basebackup", "-D", r.data, "-d", fmt.Sprintf("host=127.0.0.1 port=%d user=%s", r.otherPort, instance.ServiceRole), "-R", "-S", walSlot, "-X", "stream", "--no-sync")
	r.own(instance.RoleStandby, map[string]string{"shared_buffers": "1MB", "checkpoint_timeout": "1d", "max_wal_size": "4GB", "hot_standby": "on"})
	if err := r.a.writeMeta(1, r.e); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Start(ctx, 1); err != nil {
		t.Fatal(err)
	}
	caughtUp := func() {
		lsn := r.one(r.otherPort, "SELECT pg_current_wal_lsn()::text")
		r.wait(r.port, "SELECT (pg_last_wal_replay_lsn() >= '"+lsn+"')::text", "true")
	}
	r.must(r.otherPort, "CREATE TABLE t (i int PRIMARY KEY, v text)", "INSERT INTO t SELECT i, repeat('x', 100) FROM generate_series(1, 100000) i")
	for range 3 {
		r.must(r.otherPort, "UPDATE t SET v = md5(i::text || random()::text)")
	}
	caughtUp()
	r.must(r.otherPort, "CHECKPOINT", "SELECT pg_switch_wal()", "UPDATE t SET v = v WHERE i < 100", "CHECKPOINT")
	caughtUp()
	// The preconditions of the fault this guards against: the standby replays from where its primary holds nothing.
	cd, err := r.m.ControlData(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	start := cd["Latest checkpoint's REDO WAL file"]
	if gone, err := r.a.primaryRemoved(ctx, r.e, start[8:]); err != nil || !gone {
		t.Fatalf("the primary still has %s: %v", start, err)
	}
	r.run("pg_ctl", "stop", "-D", r.data, "-m", "immediate")
	r.write(filepath.Join(r.data, "lw61-marker"), "the same directory")
	r.run("pg_ctl", "start", "-W", "-D", r.data, "-l", r.data+"/../standby.log")
	startup := startupProcess(t, r.data)
	// The replay is held, so that the calls fall inside it however fast the machine is.
	if err := syscall.Kill(startup, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(startup, syscall.SIGCONT) }()
	for end := time.Now().Add(20 * time.Second); !r.stuck(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the standby does not answer 57P03")
		}
	}
	pid := pidOf(t, r.data)
	newer := r.e
	newer.Generation = 2
	for name, call := range map[string]func() error{
		"create":                        func() error { _, err := r.a.Create(ctx, r.e); return err },
		"create of a newer generation":  func() error { _, err := r.a.Create(ctx, newer); return err },
		"rebuild repeated":              func() error { _, err := r.a.rebuild(ctx, r.e, false, 0); return err },
		"rebuild of a newer generation": func() error { _, err := r.a.rebuild(ctx, newer, false, 0); return err },
		"rebuild of a diverged one":     func() error { _, err := r.a.rebuild(ctx, newer, true, 3); return err },
	} {
		err := call()
		t.Logf("%s: %v", name, err)
		if err == nil {
			t.Errorf("%s: a standby that does not accept connections is reported as made", name)
		}
		if _, err := os.Stat(filepath.Join(r.data, "lw61-marker")); err != nil {
			t.Fatalf("%s: the data directory was replaced: %v", name, err)
		}
		if r.m.CopyUnfinished(1) || pidOf(t, r.data) != pid || !r.stuck() {
			t.Fatalf("%s: the instance was touched (unfinished %v)", name, r.m.CopyUnfinished(1))
		}
	}
	// A segment that is not written yet is not a lost one, and a server in recovery proves nothing.
	next := r.one(r.otherPort, "SELECT substr(pg_walfile_name(pg_current_wal_lsn() + 16 * 1024 * 1024), 9)")
	if gone, err := r.a.primaryRemoved(ctx, r.e, next); err != nil || gone {
		t.Errorf("a segment to come: gone %v %v", gone, err)
	}
	if err := syscall.Kill(startup, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	caughtUp()
	dial := r.a.PrimaryConn
	r.a.PrimaryConn = func(ctx context.Context, _ Entry) (*pgx.Conn, error) { return r.connect(ctx, r.port) }
	if gone, err := r.a.primaryRemoved(ctx, r.e, "0000000000000001"); err != nil || gone {
		t.Errorf("asked a server in recovery: gone %v %v", gone, err)
	}
	r.a.PrimaryConn = dial
	if a, b := r.one(r.port, "SELECT count(*)::text || md5(string_agg(v, ',' ORDER BY i)) FROM t"), r.one(r.otherPort, "SELECT count(*)::text || md5(string_agg(v, ',' ORDER BY i)) FROM t"); a != b {
		t.Errorf("the standby differs: %s %s", a, b)
	}
}

// The fault itself on real directories: the old primary is rewound after the new one has recycled the WAL of the fork.
// It never becomes consistent, and the next call of the rebuild copies it again.
func TestRealAnOldPrimaryRewoundIntoAHoleIsCopiedAgain(t *testing.T) {
	r := newWALRig(t)
	ctx := context.Background()
	r.initdb(r.data)
	// The kept WAL is for pg_rewind: its crash recovery of the old primary must not remove what it then reads.
	r.own(instance.RolePrimary, map[string]string{"shared_buffers": "16MB", "wal_keep_size": "64MB"})
	if err := r.m.Start(ctx, 1); err != nil {
		t.Fatal(err)
	}
	r.must(r.port, "CREATE TABLE t (i int PRIMARY KEY, v text)", "INSERT INTO t SELECT i, repeat('x', 100) FROM generate_series(1, 20000) i", "CHECKPOINT")
	r.run("pg_basebackup", "-D", r.other, "-d", fmt.Sprintf("host=127.0.0.1 port=%d user=%s", r.port, instance.ServiceRole), "-R", "-X", "stream", "--no-sync")
	r.startOther()
	r.wait(r.otherPort, "SELECT count(*)::text FROM t", "20000")
	// The fork is put inside a segment, as it is in practice.
	r.must(r.port, "INSERT INTO t VALUES (20001, 'before the fork')")
	r.wait(r.otherPort, "SELECT count(*)::text FROM t", "20001")
	r.must(r.otherPort, "SELECT pg_promote()")
	r.wait(r.otherPort, "SELECT pg_is_in_recovery()::text", "false")
	// The -R of the copy above left the address of the old primary in postgresql.auto.conf, which the product never writes. The rewind and the new
	// copy would bring it to the old primary, which would then stream from itself.
	r.must(r.otherPort, "ALTER SYSTEM RESET primary_conninfo")
	// The old primary writes on alone and dies; the new one writes on and checkpoints, as after every failover.
	r.must(r.port, "UPDATE t SET v = 'lost' WHERE i < 5000")
	r.run("pg_ctl", "stop", "-D", r.data, "-m", "immediate")
	for range 3 {
		r.must(r.otherPort, "UPDATE t SET v = md5(i::text || random()::text)", "SELECT pg_switch_wal()", "CHECKPOINT")
	}
	first, err := r.a.rebuild(ctx, r.e, true, 3)
	t.Logf("first rebuild: %+v %v", first.OldPrimary, err)
	if err == nil {
		t.Fatal("the rewound standby started: there is no hole")
	}
	missing, merr := r.a.firstSegmentNotHeld(ctx, 1)
	names, _ := filepath.Glob(filepath.Join(r.data, "pg_wal", "0*"))
	for i := range names {
		names[i] = filepath.Base(names[i])
	}
	label, _ := os.ReadFile(filepath.Join(r.data, "backup_label"))
	t.Logf("missing %s %v; pg_wal %v; backup_label %q; the primary's oldest %s", missing, merr, names, strings.SplitN(string(label), "\n", 2)[0],
		r.one(r.otherPort, "SELECT min(name) FROM pg_ls_waldir() WHERE length(name) = 24"))
	// Files that the source had recycled come with the rewind: they have the names of the segments of the hole and beyond, and none of their WAL.
	old, err := os.ReadFile(filepath.Join(r.data, "pg_wal", names[len(names)-1]))
	if err != nil {
		t.Fatal(err)
	}
	for n := 0x0E; n < 0x60; n++ {
		name := filepath.Join(r.data, "pg_wal", fmt.Sprintf("0000000200000000%08X", n))
		if _, err := os.Stat(name); err != nil {
			r.write(name, string(old))
		}
	}
	if again, err := r.a.firstSegmentNotHeld(ctx, 1); err != nil || again != missing {
		t.Errorf("with recycled files the first segment that is missing is %s, not %s: %v", again, missing, err)
	}
	// (A marker written before the rewind would be gone: pg_rewind removes what the source does not have.)
	r.write(filepath.Join(r.data, "lw61-marker"), "the rewound directory")
	if _, err := r.a.rebuild(ctx, r.e, true, 3); err != nil {
		t.Fatalf("the repeated rebuild: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.data, "lw61-marker")); err == nil {
		t.Error("the directory was not copied again")
	}
	r.wait(r.port, "SELECT pg_is_in_recovery()::text", "true")
	// Written after the copy: it arrives only when the standby really streams from the new primary.
	r.must(r.otherPort, "INSERT INTO t VALUES (20002, 'after the copy')")
	lsn := r.one(r.otherPort, "SELECT pg_current_wal_lsn()::text")
	r.wait(r.port, "SELECT (pg_last_wal_replay_lsn() >= '"+lsn+"')::text", "true")
	if a, b := r.one(r.port, "SELECT count(*)::text || md5(string_agg(v, ',' ORDER BY i)) FROM t"), r.one(r.otherPort, "SELECT count(*)::text || md5(string_agg(v, ',' ORDER BY i)) FROM t"); a != b {
		t.Errorf("the standby differs: %s %s", a, b)
	}
}

// A standby that followed its primary to a new timeline and has had no restartpoint since: once that primary is gone too, the control file alone says the old
// timeline. The answer is the new one, before and after a restart of the standby, and a standby of the first timeline keeps saying that.
func TestRealTheTimelineOfAStandbyThatFollowedAPromotion(t *testing.T) {
	r := newWALRig(t)
	r.initdb(r.data)
	r.own(instance.RolePrimary, map[string]string{"shared_buffers": "16MB", "wal_keep_size": "64MB"})
	if err := r.m.Start(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	third, thirdPort := filepath.Join(r.root, "third"), pgtest.FreePort(t)
	t.Cleanup(func() { _ = exec.Command(filepath.Join(r.bin, "pg_ctl"), "stop", "-D", third, "-m", "immediate").Run() }) //nolint:gosec // test programs
	r.must(r.port, "CREATE TABLE t (i int)")
	for _, d := range []string{r.other, third} {
		r.run("pg_basebackup", "-D", d, "-d", fmt.Sprintf("host=127.0.0.1 port=%d user=%s", r.port, instance.ServiceRole), "-R", "-X", "stream", "--no-sync", "-c", "fast")
	}
	r.startOther()
	startThird := func() {
		r.run("pg_ctl", "start", "-w", "-D", third, "-l", third+".log", "-o", fmt.Sprintf("-p %d -k %s -c port=%d -c checkpoint_timeout=1d", thirdPort, filepath.Join(r.root, "s"), thirdPort))
	}
	startThird()
	timeline := func() string { return r.one(thirdPort, "SELECT ("+failover.StandbyTimelineSQL+")::text") }
	control := func() string { return r.one(thirdPort, "SELECT timeline_id::text FROM pg_control_checkpoint()") }
	r.must(r.port, "INSERT INTO t VALUES (1)")
	r.wait(r.otherPort, "SELECT count(*)::text FROM t", "1")
	r.wait(thirdPort, "SELECT count(*)::text FROM t", "1")
	if got := timeline(); got != "1" {
		t.Errorf("before the promotion: %s", got)
	}
	r.run("pg_ctl", "stop", "-D", r.data, "-m", "immediate")
	if got := timeline(); got != "1" {
		t.Errorf("without a primary: %s", got)
	}
	r.must(r.otherPort, "SELECT pg_promote()")
	r.must(thirdPort, fmt.Sprintf("ALTER SYSTEM SET primary_conninfo = 'host=127.0.0.1 port=%d user=%s'", r.otherPort, instance.ServiceRole), "SELECT pg_reload_conf()")
	r.wait(r.otherPort, "SELECT pg_is_in_recovery()::text", "false")
	r.must(r.otherPort, "INSERT INTO t VALUES (2)")
	r.wait(thirdPort, "SELECT count(*)::text FROM t", "2")
	r.run("pg_ctl", "stop", "-D", r.other, "-m", "immediate")
	r.wait(thirdPort, "SELECT count(*)::text FROM pg_stat_wal_receiver", "0")
	if got := control(); got != "1" {
		t.Fatalf("the control file says %s: this is not the state of the fault", got)
	}
	if got := timeline(); got != "2" {
		t.Errorf("after the second primary is gone: %s", got)
	}
	r.run("pg_ctl", "stop", "-D", third, "-m", "immediate")
	startThird()
	if got := timeline(); got != "2" {
		t.Errorf("after a restart (control file %s): %s", control(), got)
	}
}
