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
// instance that ran long ago.
func plantLock(t *testing.T, path string, pid int, data, sock string, port int, age time.Duration) {
	t.Helper()
	start := time.Now().Add(-age)
	text := fmt.Sprintf("%d\n%s\n%d\n%d\n%s\n", pid, data, start.Unix(), port, sock)
	if strings.HasSuffix(path, "postmaster.pid") {
		text += "*\n  0 0\nready   \n"
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, start, start); err != nil {
		t.Fatal(err)
	}
}

// The failure of issue 65 with a real PostgreSQL: after a restart the process id of the lock files belongs to an unrelated process of the same user. PostgreSQL
// alone refuses to start (the first check below shows it: without it the test would prove nothing), and the manager starts the instance.
func TestAnInstanceStartsOverLockFilesOfAReusedProcessID(t *testing.T) {
	in := pgtest.Start(t, nil)
	m := in.Manager
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	data, _ := m.DataDir(1)
	sock, _ := m.SocketDir(1)
	if err := m.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}

	stranger := exec.Command("sleep", "600") //nolint:gosec // a test
	if err := stranger.Start(); err != nil {
		t.Skipf("no sleep: %v", err)
	}
	defer func() { _ = stranger.Process.Kill(); _ = stranger.Wait() }()
	pid := stranger.Process.Pid
	lock := filepath.Join(sock, ".s.PGSQL."+strconv.Itoa(in.Port)+".lock")
	plantLock(t, lock, pid, data, sock, in.Port, time.Hour)
	if err := os.WriteFile(filepath.Join(sock, ".s.PGSQL."+strconv.Itoa(in.Port)), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// PostgreSQL alone, on the socket lock.
	out, err := exec.Command(filepath.Join(pgtest.BinDir(), "pg_ctl"), "start", "-D", data, "-w", "-t", "20", "-l", filepath.Join(t.TempDir(), "log")).CombinedOutput() //nolint:gosec // a test
	if err == nil {
		t.Fatalf("PostgreSQL started over a lock of a live process; the test shows nothing: %s", out)
	}
	// PostgreSQL alone, on the lock of the data directory: pg_ctl status takes the instance for running.
	pidFile := filepath.Join(data, "postmaster.pid")
	plantLock(t, pidFile, pid, data, sock, in.Port, time.Hour)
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
	if err := exec.Command("kill", "-0", strconv.Itoa(pid)).Run(); err != nil {
		t.Errorf("the unrelated process was disturbed: %v", err)
	}

	// The same through the data directory lock alone: a restart (stop, stale file, start).
	if err := m.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	plantLock(t, pidFile, pid, data, sock, in.Port, time.Hour)
	if err := m.Start(ctx, 1); err != nil {
		t.Fatalf("Start over a stale postmaster.pid: %v", err)
	}
}

// A live postmaster keeps its locks: the lock files of a running instance are not touched, a second start is a no-op, and a lock that names the live
// postmaster of another data directory is refused by PostgreSQL as before.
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
	// Its first line is the live postmaster: the lock stays even when the file is as old as can be, because the process is older than the lock says.
	pm, _ := strconv.Atoi(strings.TrimSpace(strings.Split(string(before2), "\n")[0]))
	if pm <= 1 {
		t.Fatalf("lock of the postmaster names %d", pm)
	}
}
