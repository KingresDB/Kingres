// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The reader of /proc, against real processes: this one, one that was started a moment ago, a zombie, one that has ended and one that never was.
func TestProcViewReadsRealProcesses(t *testing.T) {
	var pv defaultProcView
	self, err := pv.Info(os.Getpid())
	if err != nil || !self.Alive || self.Zombie {
		t.Fatalf("this process: %+v %v", self, err)
	}
	if self.Exe == "" || !strings.Contains(self.Cmdline, filepath.Base(os.Args[0])) {
		t.Errorf("exe %q, command line %q", self.Exe, self.Cmdline)
	}
	// The test binary is not PostgreSQL, and a lock that names it, with a data directory it does not work in, is proved stale.
	wd, _ := os.Getwd()
	other := t.TempDir()
	if got := staleProof(lockFile{pid: os.Getpid(), dataDir: other}, pv); got == "" {
		t.Error("a program that is not PostgreSQL was not seen")
	}
	if same, known := pv.SameCwd(os.Getpid(), wd); !known || !same {
		t.Errorf("working directory: same=%v known=%v", same, known)
	}
	if same, known := pv.SameCwd(os.Getpid(), other); !known || same {
		t.Errorf("another directory: same=%v known=%v", same, known)
	}
	// By inode, not by string: a link to the working directory is the same directory.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(wd, link); err != nil {
		t.Fatal(err)
	}
	if same, known := pv.SameCwd(os.Getpid(), link); !known || !same {
		t.Errorf("a link to the working directory: same=%v known=%v", same, known)
	}
	// What cannot be looked at proves nothing.
	if _, known := pv.SameCwd(os.Getpid(), filepath.Join(other, "gone")); known {
		t.Error("a directory that does not exist was compared")
	}
	if _, known := pv.SameCwd(1<<22+12345, wd); known {
		t.Error("a process that does not exist was compared")
	}

	cmd := exec.Command("sleep", "30") //nolint:gosec // a test
	cmd.Dir = other
	if err := cmd.Start(); err != nil {
		t.Skipf("no sleep: %v", err)
	}
	pid := cmd.Process.Pid
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	// the child has just been started: its command line is empty until it has called exec
	var sl procInfo
	for i := 0; i < 100; i++ {
		if sl, err = pv.Info(pid); err != nil || strings.HasPrefix(sl.Cmdline, "sleep") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || !sl.Alive || filepath.Base(sl.Exe) == "" || !strings.HasPrefix(sl.Cmdline, "sleep") {
		t.Fatalf("a child: %+v %v", sl, err)
	}
	// A lock that names the child and the data directory it works in: it may be the postmaster (nothing proved), apart from the program.
	if !notPostgres(sl) {
		t.Error("sleep taken for PostgreSQL")
	}
	if same, known := pv.SameCwd(pid, other); !known || !same {
		t.Errorf("the working directory of the child: same=%v known=%v", same, known)
	}

	// A zombie: a child that has ended and was not waited for.
	z := exec.Command("true")
	if err := z.Start(); err != nil {
		t.Skipf("no true: %v", err)
	}
	defer func() { _ = z.Wait() }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		zi, err := pv.Info(z.Process.Pid)
		if err == nil && zi.Alive && zi.Zombie {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child did not become a zombie: %+v %v", zi, err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if gone, err := pv.Info(pid); err != nil || gone.Alive {
		t.Errorf("an ended process: %+v %v", gone, err)
	}
}

// The table of /proc/sysvipc/shm (header, key, id, permissions, size, creator, last operator, nattch).
func TestShmTableIsRead(t *testing.T) {
	table := "       key      shmid perms                  size  cpid  lpid nattch   uid   gid  cuid  cgid      atime      dtime      ctime                   rss                  swap\n" +
		"   5432001          7   600                 56  1000  1001      3  1000  1000  1000  1000          0          0 1700000000                     0                     0\n" +
		"  -5432002          9   600                 56  1000  1001      0  1000  1000  1000  1000          0          0 1700000000                     0                     0\n"
	cases := []struct {
		key, id uint64
		want    bool
	}{
		{5432001, 7, true},
		{5432001, 8, false}, // the id decides; the key alone does not
		{5432002, 9, false}, // exists, nobody attached
		{4294967296 - 5432002, 9, false},
		{1, 99, false}, // no such segment
	}
	for _, c := range cases {
		if got := shmAttached(table, c.key, c.id); got != c.want {
			t.Errorf("key %d id %d: %v, want %v", c.key, c.id, got, c.want)
		}
	}
	// The real table of this namespace is readable.
	if _, err := (defaultShmView{}).Attached(1, 1<<30); err != nil {
		t.Skipf("no /proc/sysvipc/shm: %v", err)
	}
}

// The clock-step case with a real process (the review's H1): a genuine postmaster (a program named postgres that works in the data directory) whose lock file
// says it started a year before, or a day after, the process did. Nothing may remove its lock files, whatever the clock said when they were written.
func TestAGenuinePostmasterKeepsItsLocksWhateverTheClockSaid(t *testing.T) {
	m, data, sock := staleMgr(t, nil, fakeShm{})
	m.procs = nil // the real /proc
	bin := filepath.Join(t.TempDir(), "postgres")
	src, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	in, err := os.ReadFile(src)
	if err != nil {
		t.Skip(err)
	}
	if err := os.WriteFile(bin, in, 0o755); err != nil { //nolint:gosec // a test binary
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "600") //nolint:gosec // a test
	cmd.Dir = data
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot run a copy of sleep: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	pidFile := filepath.Join(data, "postmaster.pid")
	lock := filepath.Join(sock, ".s.PGSQL.5432.lock")
	for _, shift := range []time.Duration{-365 * 24 * time.Hour, -time.Hour, 24 * time.Hour} {
		when := time.Now().Add(shift)
		for _, p := range []string{pidFile, lock} {
			if err := os.WriteFile(p, []byte(lockText(cmd.Process.Pid, data, when)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, when, when); err != nil {
				t.Fatal(err)
			}
		}
		m.clearStaleSocketLocks(sock, data)
		if up, err := m.Running(context.Background(), 1); err != nil || !up {
			t.Fatalf("lock written %v from now: Running %v %v", shift, up, err)
		}
		for _, p := range []string{pidFile, lock} {
			if !exists(p) {
				t.Fatalf("lock written %v from now: %s was removed", shift, p)
			}
		}
	}
}

// M1 with a real Unix socket: a listener on <socket dir>/.s.PGSQL.<port> keeps the lock; the same file with nobody listening (a stale socket) does not.
func TestARealListeningSocketKeepsTheLocks(t *testing.T) {
	unrelated := fakeProcs{48: {Alive: true, Exe: "/usr/bin/sleep", Cmdline: "sleep 600"}}
	other, err := os.MkdirTemp("", "kws")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(other) })
	sockPath := filepath.Join(other, ".s.PGSQL.5432")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skip("no unix sockets here: ", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	m, data, sock := staleMgr(t, unrelated, fakeShm{})
	lock := filepath.Join(sock, ".s.PGSQL.5432.lock")
	if err := os.WriteFile(lock, []byte(lockTextSock(48, data, "5432", other)), 0o600); err != nil {
		t.Fatal(err)
	}
	m.clearStaleSocketLocks(sock, data)
	if !exists(lock) {
		t.Fatal("a lock was removed although a postmaster accepts connections on its socket")
	}
	_ = ln.Close() // the listener is gone: its socket file is gone
	m.clearStaleSocketLocks(sock, data)
	if exists(lock) {
		t.Fatal("a socket nobody listens on kept the lock")
	}
}
