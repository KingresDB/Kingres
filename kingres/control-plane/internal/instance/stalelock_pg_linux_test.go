// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// plantLock writes a lock file as PostgreSQL does (pid, data directory, start time, port, socket directory) and gives it the age of the lock of an
// instance that ran long ago. A postmaster.pid has the shared memory line shm ("" for none yet).
func plantLock(t *testing.T, path string, pid int, data, sock string, port int, age time.Duration, shm string) {
	t.Helper()
	start := time.Now().Add(-age)
	text := fmt.Sprintf("%d\n%s\n%d\n%d\n%s\n", pid, data, start.Unix(), port, sock)
	if strings.HasSuffix(path, "postmaster.pid") {
		text += "*\n" + shm + "\nready   \n"
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, start, start); err != nil {
		t.Fatal(err)
	}
}

// childOf returns the process id of a child of pid whose command line starts with prefix; the logger when there is one, else any helper process.
func childOf(t *testing.T, parent int) int {
	t.Helper()
	best := 0
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(stat)
		f := strings.Fields(s[strings.LastIndex(s, ")")+1:])
		if len(f) < 2 || f[1] != strconv.Itoa(parent) {
			continue
		}
		cmd, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		c := string(cmd)
		if strings.HasPrefix(c, "postgres: logger") {
			return pid
		}
		if strings.HasPrefix(c, "postgres:") && best == 0 {
			best = pid
		}
	}
	if best == 0 {
		t.Fatalf("no helper process of the postmaster %d", parent)
	}
	return best
}

func postmasterPID(t *testing.T, data string) (int, string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(data, "postmaster.pid"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || len(lines) < 7 {
		t.Fatalf("postmaster.pid: %q", b)
	}
	return pid, lines[6]
}

// The failure of issue 65 with a real PostgreSQL: after a restart the process id of the lock files belongs to an unrelated process. Two cases, the second
// being the reporter's: a program that is not PostgreSQL, and a PostgreSQL helper process (the logger) of ANOTHER instance. PostgreSQL alone refuses to start
// (the first check shows it: without it the test would prove nothing), and the manager starts the instance.
func TestAnInstanceStartsOverLockFilesOfAReusedProcessID(t *testing.T) {
	in := pgtest.Start(t, nil)
	other := pgtest.Start(t, nil) // the other instance, whose helper process holds the reused id
	m := in.Manager
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	data, _ := m.DataDir(1)
	sock, _ := m.SocketDir(1)
	odata, _ := other.Manager.DataDir(1)
	opm, _ := postmasterPID(t, odata)
	logger := childOf(t, opm)
	if err := m.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}

	stranger := exec.Command("sleep", "600") //nolint:gosec // a test
	if err := stranger.Start(); err != nil {
		t.Skipf("no sleep: %v", err)
	}
	defer func() { _ = stranger.Process.Kill(); _ = stranger.Wait() }()

	lock := filepath.Join(sock, ".s.PGSQL."+strconv.Itoa(in.Port)+".lock")
	pidFile := filepath.Join(data, "postmaster.pid")
	for _, c := range []struct {
		name string
		pid  int
	}{{"a program that is not PostgreSQL", stranger.Process.Pid}, {"the logger of another instance", logger}} {
		t.Run(c.name, func(t *testing.T) {
			plantLock(t, lock, c.pid, data, sock, in.Port, time.Hour, "")
			if err := os.WriteFile(filepath.Join(sock, ".s.PGSQL."+strconv.Itoa(in.Port)), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			// PostgreSQL alone, on the socket lock.
			out, err := exec.Command(filepath.Join(pgtest.BinDir(), "pg_ctl"), "start", "-D", data, "-w", "-t", "20", "-l", filepath.Join(t.TempDir(), "log")).CombinedOutput() //nolint:gosec // a test
			if err == nil {
				_ = exec.Command(filepath.Join(pgtest.BinDir(), "pg_ctl"), "stop", "-D", data, "-m", "immediate").Run() //nolint:gosec // a test
				t.Fatalf("PostgreSQL started over a lock of a live process; the test shows nothing: %s", out)
			}
			// PostgreSQL alone, on the lock of the data directory: pg_ctl status takes the reused id for a postmaster.
			plantLock(t, pidFile, c.pid, data, sock, in.Port, time.Hour, "")
			if out, err := exec.Command(filepath.Join(pgtest.BinDir(), "pg_ctl"), "status", "-D", data).CombinedOutput(); err != nil { //nolint:gosec // a test
				t.Fatalf("pg_ctl status does not take the reused id for a postmaster: %v: %s", err, out)
			}

			// The manager: not running (the lock of the data directory is stale), and the start removes the socket lock.
			if up, err := m.Running(ctx, 1); err != nil || up {
				t.Fatalf("Running over a stale postmaster.pid: %v %v", up, err)
			}
			if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
				t.Errorf("postmaster.pid stayed: %v", err)
			}
			if err := m.Start(ctx, 1); err != nil {
				t.Fatalf("Start over stale lock files: %v", err)
			}
			if up, err := m.Running(ctx, 1); err != nil || !up {
				t.Fatalf("not running after the start: %v %v", up, err)
			}
			if err := exec.Command("kill", "-0", strconv.Itoa(c.pid)).Run(); err != nil {
				t.Errorf("the unrelated process was disturbed: %v", err)
			}
			// The same through the data directory lock alone: a restart (stop, stale file, start).
			if err := m.Stop(ctx, 1); err != nil {
				t.Fatal(err)
			}
			plantLock(t, pidFile, c.pid, data, sock, in.Port, time.Hour, "")
			if err := m.Start(ctx, 1); err != nil {
				t.Fatalf("Start over a stale postmaster.pid: %v", err)
			}
			if err := m.Stop(ctx, 1); err != nil {
				t.Fatal(err)
			}
		})
	}
	// The other instance was not disturbed.
	if up, err := other.Manager.Running(ctx, 1); err != nil || !up {
		t.Errorf("the other instance: %v %v", up, err)
	}
}

// A live postmaster keeps its locks: the lock files of a running instance are not touched, a second start is a no-op, and a lock whose written time is
// anywhere (the clock moved forward or back after the postmaster started: a step of NTP after a resume) does not make a genuine postmaster a stranger.
func TestTheLocksOfALivePostmasterAreNotTouched(t *testing.T) {
	in := pgtest.Start(t, nil)
	m := in.Manager
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	data, _ := m.DataDir(1)
	sock, _ := m.SocketDir(1)
	pidFile := filepath.Join(data, "postmaster.pid")
	lock := filepath.Join(sock, ".s.PGSQL."+strconv.Itoa(in.Port)+".lock")
	before1, err1 := os.ReadFile(pidFile)
	before2, err2 := os.ReadFile(lock)
	if err1 != nil || err2 != nil {
		t.Fatalf("lock files of a running instance: %v %v", err1, err2)
	}
	for i := 0; i < 3; i++ {
		if up, err := m.Running(ctx, 1); err != nil || !up {
			t.Fatalf("Running: %v %v", up, err)
		}
		if err := m.Start(ctx, 1); err != nil {
			t.Fatalf("Start of a running instance: %v", err)
		}
	}
	after1, _ := os.ReadFile(pidFile)
	after2, _ := os.ReadFile(lock)
	if string(before1) != string(after1) || string(before2) != string(after2) {
		t.Fatal("a lock file of the live postmaster changed")
	}
	pm, _ := strconv.Atoi(strings.TrimSpace(strings.Split(string(before2), "\n")[0]))
	if pm <= 1 {
		t.Fatalf("lock of the postmaster names %d", pm)
	}

	// The clock-step case: the start time that the postmaster wrote, and the age of both files, moved a year back and a day forward. The lock of a live
	// postmaster must stay and the instance must stay running (before 0.3.1's review fix a proof by time deleted it).
	for _, shift := range []time.Duration{-365 * 24 * time.Hour, 24 * time.Hour} {
		when := time.Now().Add(shift)
		for _, p := range []struct {
			path string
			orig []byte
		}{{pidFile, before1}, {lock, before2}} {
			lines := strings.Split(string(p.orig), "\n")
			lines[2] = strconv.FormatInt(when.Unix(), 10)
			if err := os.WriteFile(p.path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p.path, when, when); err != nil {
				t.Fatal(err)
			}
		}
		if up, err := m.Running(ctx, 1); err != nil || !up {
			t.Fatalf("clock moved %v: Running %v %v", shift, up, err)
		}
		if err := m.Start(ctx, 1); err != nil {
			t.Fatalf("clock moved %v: Start %v", shift, err)
		}
		for _, p := range []string{pidFile, lock} {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("clock moved %v: %s was removed: %v", shift, p, err)
			}
		}
	}
	if err := os.WriteFile(pidFile, before1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, before2, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The veto with a real segment: the lock of an instance names a process that is plainly not PostgreSQL, but the postmaster.pid of that instance names the
// shared memory segment of a live postmaster (as a postmaster of another process id namespace would, whose process id means something else here). Nothing is
// removed, and the instance still counts as running, as before.
func TestALockWithAttachedSharedMemoryIsKept(t *testing.T) {
	in := pgtest.Start(t, nil)
	live := pgtest.Start(t, nil)
	m := in.Manager
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	data, _ := m.DataDir(1)
	sock, _ := m.SocketDir(1)
	ldata, _ := live.Manager.DataDir(1)
	_, shm := postmasterPID(t, ldata) // the segment of a running postmaster, with processes attached
	if err := m.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	stranger := exec.Command("sleep", "600") //nolint:gosec // a test
	if err := stranger.Start(); err != nil {
		t.Skipf("no sleep: %v", err)
	}
	defer func() { _ = stranger.Process.Kill(); _ = stranger.Wait() }()
	lock := filepath.Join(sock, ".s.PGSQL."+strconv.Itoa(in.Port)+".lock")
	pidFile := filepath.Join(data, "postmaster.pid")
	plantLock(t, lock, stranger.Process.Pid, data, sock, in.Port, time.Hour, "")
	plantLock(t, pidFile, stranger.Process.Pid, data, sock, in.Port, time.Hour, shm)
	if up, err := m.Running(ctx, 1); err != nil || !up {
		t.Fatalf("Running (pg_ctl takes the id for a postmaster, the veto keeps the files): %v %v", up, err)
	}
	// The start takes the instance for running (pg_ctl status does), so it is a no-op here: nothing is started and nothing is removed.
	_ = m.Start(ctx, 1)
	for _, p := range []string{lock, pidFile} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was removed: %v", p, err)
		}
	}
	if up, err := live.Manager.Running(ctx, 1); err != nil || !up {
		t.Errorf("the live instance: %v %v", up, err)
	}
}
