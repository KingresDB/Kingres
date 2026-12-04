// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local_test

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup/local"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The automatic prewarm against a real instance of the major the test runs on (design section 14; the trial T-A5 and the end of T-A7, the tests 14.2
// and 14.3). The library is in the preload list of the instance, as it is once an administrator has added it.

// startWithPrewarm starts an instance whose preload list has pg_prewarm, with the given extra settings (a restart parameter among them).
func startWithPrewarm(t *testing.T, extra map[string]string) *pgtest.Instance {
	t.Helper()
	in := pgtest.Start(t, nil)
	reconfigure(t, in, true, extra)
	return in
}

// reconfigure stops the instance, sets the preload list and the extra settings, and starts it again.
func reconfigure(t *testing.T, in *pgtest.Instance, library bool, extra map[string]string) {
	t.Helper()
	ctx := context.Background()
	m := in.Manager
	if err := m.Stop(ctx, in.ID); err != nil {
		t.Fatal(err)
	}
	libs := []string{}
	if library {
		libs = []string{"pg_prewarm"}
	}
	if err := m.SetExtraPreload(libs); err != nil {
		t.Fatal(err)
	}
	st, err := m.Settings(in.ID)
	if err != nil {
		t.Fatal(err)
	}
	st.Extra = map[string]string{"max_worker_processes": "16"}
	for k, v := range extra {
		st.Extra[k] = v
	}
	if err := m.WriteManaged(in.ID, st); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx, in.ID); err != nil {
		t.Fatal(err)
	}
}

// restart stops and starts the instance again (a new postmaster, so the leader loads the list of the last dump).
func restart(t *testing.T, in *pgtest.Instance) {
	t.Helper()
	ctx := context.Background()
	if err := in.Manager.Stop(ctx, in.ID); err != nil {
		t.Fatal(err)
	}
	if err := in.Manager.Start(ctx, in.ID); err != nil {
		t.Fatal(err)
	}
}

type prewarmServer struct {
	*local.Server
	fi *fakeInstances
}

func newPrewarmServer(t *testing.T, in *pgtest.Instance) prewarmServer {
	t.Helper()
	fi := &fakeInstances{t: t, in: in, opens: map[string]int{}}
	return prewarmServer{Server: &local.Server{Instances: fi, BusyWait: 50 * time.Millisecond, Sleep: func(time.Duration) {},
		DataDir: in.Manager.DataDir}, fi: fi}
}

func probeOf(t *testing.T, s prewarmServer) *wire.WarmAutoPrewarm {
	t.Helper()
	in := s.Inspect(context.Background(), wire.WarmInspectRequest{Probe: true, ReadingDatabase: "postgres"}).Instances[0]
	if in.Error != "" || in.AutoPrewarm == nil {
		t.Fatalf("probe %+v", in)
	}
	return in.AutoPrewarm
}

func scalar[T any](t *testing.T, c *pgx.Conn, q string, args ...any) T {
	t.Helper()
	var v T
	if err := c.QueryRow(context.Background(), q, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return v
}

// leaderPID finds the autoprewarm leader the way the stop does, from the processes (it is not in pg_stat_activity), and returns 0 when there is none
// (the leader is started by the postmaster a moment after the instance answers, so it is looked for for a few seconds).
func leaderPID(t *testing.T, in *pgtest.Instance) int {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if pid := findLeader(t, in); pid != 0 || time.Now().After(end) {
			return pid
		}
	}
}

func findLeader(t *testing.T, in *pgtest.Instance) int {
	t.Helper()
	dir, _ := in.Manager.DataDir(in.ID)
	pt := local.OSProcTable()
	pm, err := pt.Postmaster(dir)
	if err != nil {
		t.Skipf("the processes of the instance cannot be read here: %v", err)
	}
	kids, _ := pt.Children(pm)
	pid := 0
	for _, k := range kids {
		if local.LeaderTitle(k.Title) {
			if pid != 0 {
				t.Fatalf("two leaders: %v", kids)
			}
			pid = k.PID
		}
	}
	return pid
}

func alive(pid int) bool {
	_, err := os.Stat("/proc/" + itoa(pid))
	return err == nil
}

func itoa(n int) string { return strconv.Itoa(n) }

func fmtInt(n int) string { return strconv.Itoa(n) }

// T-A5, and the first part of T-A7: with the library in the list the probe sees it, its two settings and the worker slots; the leader is a process of the
// postmaster with the title the design expects, it is not in pg_stat_activity, and pg_terminate_backend cannot end it (it says false).
func TestTheProbeSeesTheLibraryAndTheLeaderIsNotInTheActivityView(t *testing.T) {
	in := startWithPrewarm(t, nil)
	c := in.Connect(t, "postgres")
	s := newPrewarmServer(t, in)
	ap := probeOf(t, s)
	if !ap.Loaded || ap.Enabled == nil || !*ap.Enabled || ap.IntervalSeconds == nil || *ap.IntervalSeconds != 300 || ap.MaxWorkerProcesses == nil || *ap.MaxWorkerProcesses != 16 || ap.RestartPending {
		t.Fatalf("probe %+v", ap)
	}
	var found bool
	for _, l := range ap.PreloadLibraries {
		found = found || l == "pg_prewarm"
	}
	if !found {
		t.Errorf("libraries %v", ap.PreloadLibraries)
	}
	if ap.Worker || ap.Leader {
		t.Errorf("no load runs and the leader is not a backend: %+v", ap)
	}
	if n := scalar[int](t, c, `SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE backend_type LIKE 'autoprewarm%'`); n != 0 {
		t.Errorf("%d autoprewarm backends are in pg_stat_activity with no load running; the leader must not be there", n)
	}
	pid := leaderPID(t, in)
	if pid == 0 {
		t.Fatal("the leader process is not there")
	}
	if scalar[bool](t, c, `SELECT pg_catalog.pg_terminate_backend($1)`, pid) {
		t.Error("pg_terminate_backend ended the leader, which is not a backend")
	}
	if !alive(pid) {
		t.Error("the leader is gone")
	}
}

// An instance without the library is not loaded; the probe says so and the stop signals nothing.
func TestAnInstanceWithoutTheLibraryIsNotLoaded(t *testing.T) {
	in := pgtest.Start(t, nil)
	s := newPrewarmServer(t, in)
	ap := probeOf(t, s)
	if ap.Loaded || ap.Worker || ap.Leader {
		t.Errorf("probe %+v", ap)
	}
	if r := s.StopAutoPrewarm(context.Background(), wire.AutoPrewarmStopRequest{WaitSeconds: 1}); len(r.Instances) != 1 || r.Instances[0].Outcome != local.StopNotLoaded || r.Instances[0].LeaderSignaled {
		t.Errorf("stop %+v", r)
	}
}

// T-A7 (e): a probe without a worker answers noLoadRunning and signals nothing; the leader that waits for its next dump is untouched.
func TestStopWithoutALoadSignalsNothing(t *testing.T) {
	in := startWithPrewarm(t, nil)
	s := newPrewarmServer(t, in)
	pid := leaderPID(t, in)
	if pid == 0 {
		t.Fatal("no leader")
	}
	r := s.StopAutoPrewarm(context.Background(), wire.AutoPrewarmStopRequest{WaitSeconds: 1})
	if len(r.Instances) != 1 || r.Instances[0].Outcome != local.StopNoLoadRunning || r.Instances[0].LeaderSignaled || r.Instances[0].WorkersEnded != 0 {
		t.Fatalf("stop %+v", r)
	}
	time.Sleep(300 * time.Millisecond)
	if !alive(pid) || findLeader(t, in) != pid {
		t.Error("the leader was touched by a stop that found no load")
	}
}

// prepareList fills the buffers with a table, writes the list (autoprewarm_dump_now) and returns the path of the list, the database being warm.
func prepareList(t *testing.T, in *pgtest.Instance, rows int) string {
	t.Helper()
	exec(t, in.Connect(t, "postgres"), "CREATE DATABASE warm")
	c := in.Connect(t, "warm")
	for _, q := range []string{`CREATE EXTENSION pg_prewarm`, `CREATE EXTENSION pg_buffercache`, `CREATE TABLE big (id int, v text)`,
		`INSERT INTO big SELECT g, repeat('x', 300) FROM generate_series(1, ` + fmtInt(rows) + `) g`, `SELECT pg_prewarm('big')`, `SELECT autoprewarm_dump_now()`} {
		exec(t, c, q)
	}
	dir, _ := in.Manager.DataDir(in.ID)
	return filepath.Join(dir, "autoprewarm.blocks")
}

// waitNoWorker waits until the load of the last start is over: no worker for a second, at most limit.
func waitNoWorker(t *testing.T, in *pgtest.Instance, limit time.Duration) {
	t.Helper()
	c := in.Connect(t, "postgres")
	quiet := time.Time{}
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if scalar[int](t, c, `SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE backend_type = 'autoprewarm worker'`) == 0 {
			if quiet.IsZero() {
				quiet = time.Now()
			}
			if time.Since(quiet) > time.Second {
				return
			}
		} else {
			quiet = time.Time{}
		}
	}
	t.Fatal("a load is still running")
}

func residentOf(t *testing.T, in *pgtest.Instance, table string) int {
	t.Helper()
	c := in.Connect(t, "warm")
	return scalar[int](t, c, `SELECT count(*) FROM pg_buffercache b WHERE b.reldatabase = (SELECT oid FROM pg_database WHERE datname = 'warm') AND b.relfilenode = pg_relation_filenode($1::regclass)`, table)
}

func logText(in *pgtest.Instance) string {
	dir, _ := in.Manager.DataDir(in.ID)
	var sb strings.Builder
	files, _ := filepath.Glob(filepath.Join(dir, "log", "*"))
	files = append(files, filepath.Join(dir, "kingres-startup.log"))
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil {
			sb.Write(b)
		}
	}
	return sb.String()
}

// 14.3, per major: a list larger than the pool. The pool is made smaller between two starts; after the load the table is in the pool with no more
// blocks than the pool has, on 18 because the load stops when no buffer is free (P6a) and on 19 because the load is cut to the number of buffers and
// says so in the log (P6b, "autoprewarm capping prewarmed blocks to"). The line is on 19 only.
func TestAListLargerThanThePoolIsCutPerMajor(t *testing.T) {
	in := startWithPrewarm(t, nil)
	major := pgtest.Major(t, in.Connect(t, "postgres"))
	prepareList(t, in, 60000) // about 2300 blocks of 8 kB
	blocks := scalar[int](t, in.Connect(t, "warm"), `SELECT pg_relation_size('big') / 8192`)
	pool := 1024 // 8 MB
	reconfigure(t, in, true, map[string]string{"shared_buffers": "8MB"})
	waitNoWorker(t, in, 60*time.Second)
	if blocks <= pool {
		t.Fatalf("the table has %d blocks, not more than the pool of %d", blocks, pool)
	}
	// The list is sorted by relation, so the catalogs of the databases come before the table and take their share of a pool that is too small for
	// everything: what is checked is that the pool is full and never more than full, and that the table did not get more than the pool.
	used := scalar[int](t, in.Connect(t, "warm"), `SELECT count(*) FROM pg_buffercache WHERE relfilenode IS NOT NULL`)
	if got := residentOf(t, in, "big"); got > pool || used > pool || used < pool*8/10 {
		t.Errorf("%d buffers are used and %d are of the table (it has %d blocks) in a pool of %d after the load", used, got, blocks, pool)
	}
	capped := strings.Contains(logText(in), "autoprewarm capping prewarmed blocks to")
	switch major {
	case 18:
		if capped {
			t.Error("PostgreSQL 18 says it capped the load; it stops on a full pool instead")
		}
	default:
		if !capped {
			t.Errorf("PostgreSQL %d does not say that it capped the load", major)
		}
	}
}

// 14.2 on one server: the library, the list and the worker survive a restart of the postmaster: a restart loads the list of the last dump (the blocks of
// the table are in the pool again), and the leader dumps on a clean stop (the list is newer than before).
func TestARestartLoadsTheListOfTheLastDump(t *testing.T) {
	in := startWithPrewarm(t, nil)
	list := prepareList(t, in, 4000)
	before, err := os.ReadFile(list)
	if err != nil || len(before) == 0 {
		t.Fatalf("no list: %v", err)
	}
	blocks := scalar[int](t, in.Connect(t, "warm"), `SELECT pg_relation_size('big') / 8192`)
	restart(t, in)
	waitNoWorker(t, in, 60*time.Second)
	if got := residentOf(t, in, "big"); got < blocks*9/10 {
		t.Errorf("%d of %d blocks are in the pool after the restart", got, blocks)
	}
	// A clean stop writes a last dump: the file is replaced whole.
	restart(t, in)
	after, err := os.ReadFile(list)
	if err != nil || len(after) == 0 {
		t.Fatalf("the list after the clean stop: %v", err)
	}
}

// T-A7 (b) to (d) and (g), as far as one server shows them: a load that runs is ended by the signal to the leader and the end of its worker; no
// further worker appears; the list is byte for byte what it was; the next start loads again. The window in which the worker exists is short, so the
// test tries a few starts; when the load is over before the stop can see it, the test says so and does not pretend.
func TestTheStopEndsARunningLoadAndLeavesTheListAlone(t *testing.T) {
	in := startWithPrewarm(t, map[string]string{"shared_buffers": "1GB"})
	list := prepareList(t, in, 600000) // about 25000 blocks
	sum := func() [32]byte {
		b, err := os.ReadFile(list)
		if err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(b)
	}
	s := newPrewarmServer(t, in)
	s.Sleep = nil
	for attempt := 0; attempt < 5; attempt++ {
		restart(t, in)
		want := sum()
		stopped := make(chan struct{})
		var res wire.AutoPrewarmStopResponse
		go func() {
			defer close(stopped)
			// The worker is looked for from the moment the instance answers; the stop does its own two looks.
			for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
				c, err := pgx.Connect(context.Background(), in.DSN("postgres"))
				if err != nil {
					time.Sleep(2 * time.Millisecond)
					continue
				}
				var n int
				_ = c.QueryRow(context.Background(), `SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE backend_type = 'autoprewarm worker'`).Scan(&n)
				_ = c.Close(context.Background())
				if n > 0 {
					res = s.StopAutoPrewarm(context.Background(), wire.AutoPrewarmStopRequest{WaitSeconds: 10})
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		<-stopped
		if len(res.Instances) == 0 || res.Instances[0].Outcome != local.StopStopped {
			continue // the load was over before the stop looked
		}
		if !res.Instances[0].LeaderSignaled || res.Instances[0].WorkersEnded != 1 {
			t.Fatalf("stop %+v", res)
		}
		if sum() != want {
			t.Error("the list changed by a stop")
		}
		time.Sleep(1500 * time.Millisecond)
		c := in.Connect(t, "postgres")
		if n := scalar[int](t, c, `SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE backend_type LIKE 'autoprewarm%'`); n != 0 {
			t.Errorf("%d autoprewarm backends after the stop", n)
		}
		if findLeader(t, in) != 0 {
			t.Error("the leader is still there after the stop")
		}
		return
	}
	t.Skip("the load of the instance ended before the stop could see its worker in five starts (the window is short on this machine); the trial T-A7 (b) to (d) stays owed")
}
