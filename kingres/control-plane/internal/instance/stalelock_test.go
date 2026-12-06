// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// fakeProcs is a procView with a table of processes.
type fakeProcs map[int]procInfo

func (f fakeProcs) Info(pid int) (procInfo, error) {
	if pid == -1 {
		return procInfo{}, errors.New("no /proc")
	}
	return f[pid], nil // a pid that is not in the table is dead
}

var lockTime = time.Unix(1_700_000_000, 0)

// lockText is a lock file as PostgreSQL writes it (postmaster.pid has more lines; the first three are what is read).
func lockText(pid int, data string, start time.Time) string {
	return strconv.Itoa(pid) + "\n" + data + "\n" + strconv.FormatInt(start.Unix(), 10) + "\n5432\n/sock\n*\n  1234 5678\nready   \n"
}

func TestParseLockNeedsAWholeFile(t *testing.T) {
	d := filepath.ToSlash(t.TempDir())
	l, ok := parseLock([]byte(lockText(48, d, lockTime)))
	if !ok || l.pid != 48 || l.dataDir != d || !l.start.Equal(lockTime) {
		t.Fatalf("a whole file: %+v %v", l, ok)
	}
	for name, text := range map[string]string{
		"empty":        "",
		"one line":     "1",
		"pid 1":        lockText(1, d, lockTime),
		"not a pid":    lockText(0, d, lockTime),
		"relative dir": "48\ndata\n1700000000\n5432\n",
		"no time":      "48\n" + d + "\nsoon\n5432\n",
		"cut off":      "48\n" + d + "\n1700000000",
	} {
		if _, ok := parseLock([]byte(text)); ok {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestStaleLockReasons(t *testing.T) {
	data := t.TempDir()
	l := lockFile{pid: 48, dataDir: data, start: lockTime}
	other := t.TempDir()
	cases := []struct {
		name  string
		info  procInfo
		stale bool
	}{
		{"dead", procInfo{}, false},
		{"zombie", procInfo{Alive: true, Zombie: true}, true},
		{"started a day after the lock (the logger of issue 65)", procInfo{Alive: true, Start: lockTime.Add(24 * time.Hour), Cmdline: "postgres: logger ", Cwd: data}, true},
		{"started a minute after the lock", procInfo{Alive: true, Start: lockTime.Add(time.Minute), Cmdline: "postgres -D " + data}, true},
		{"started within the margin", procInfo{Alive: true, Start: lockTime.Add(startMargin), Cmdline: "postgres -D " + data, Cwd: data}, false},
		{"the postmaster itself", procInfo{Alive: true, Start: lockTime.Add(-time.Second), Cmdline: "/opt/kingres/bin/postgres -D " + data, Cwd: data}, false},
		{"older but another program", procInfo{Alive: true, Start: lockTime.Add(-time.Hour), Cmdline: "/usr/sbin/cron -f"}, true},
		{"older postgres that works elsewhere than the lock says", procInfo{Alive: true, Start: lockTime.Add(-time.Hour), Cmdline: "postgres -D " + other, Cwd: other}, true},
		{"older postgres, working directory unknown", procInfo{Alive: true, Start: lockTime.Add(-time.Hour), Cmdline: "postgres -D " + data}, false},
		{"nothing known but alive", procInfo{Alive: true}, false},
	}
	for _, c := range cases {
		got := staleLockReason(l, lockTime, fakeProcs{48: c.info})
		if (got != "") != c.stale {
			t.Errorf("%s: reason %q, want stale=%v", c.name, got, c.stale)
		}
	}
	// A file written later than the postmaster started (it rewrites postmaster.pid) must not loosen the proof: the earlier time counts.
	if got := staleLockReason(l, lockTime.Add(48*time.Hour), fakeProcs{48: {Alive: true, Start: lockTime.Add(time.Hour), Cmdline: "postgres"}}); got == "" {
		t.Error("a recent mtime hid a process that started after the postmaster")
	}
	// and one that is older than the recorded start (a clock that moved) is the bound.
	if got := staleLockReason(l, lockTime.Add(-time.Hour), fakeProcs{48: {Alive: true, Start: lockTime.Add(-time.Minute), Cmdline: "postgres", Cwd: data}}); got == "" {
		t.Error("the modification time was not used as the bound")
	}
	if got := staleLockReason(l, lockTime, fakeProcs{-1: {}}); got != "" {
		t.Errorf("no /proc must prove nothing: %q", got)
	}
	l.pid = -1
	if got := staleLockReason(l, lockTime, fakeProcs{}); got != "" {
		t.Errorf("an unreadable /proc removed a lock: %q", got)
	}
}

// staleMgr is a Manager over a fake pg_ctl whose status says "running" (exit 0), as it does for any live process id.
func staleMgr(t *testing.T, procs fakeProcs) (*Manager, string, string) {
	t.Helper()
	m := fakeManager(t)
	m.procs = procs
	m.runner = func(_ context.Context, prog string, args ...string) (string, error) {
		if prog == "pg_ctl" && len(args) > 0 && args[0] == "status" {
			return "pg_ctl: server is running", nil
		}
		return "", errors.New("unexpected " + prog)
	}
	dir, _ := m.Dir(1)
	data, _ := m.DataDir(1)
	sock, _ := m.SocketDir(1)
	for _, d := range []string{data, sock} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mk, _ := json.Marshal(Marker{NodeID: 1, Port: 5432, CreatedAt: time.Now(), Magic: markerMagic})
	if err := os.WriteFile(filepath.Join(dir, MarkerName), mk, 0o600); err != nil {
		t.Fatal(err)
	}
	return m, data, sock
}

func TestRunningIgnoresAStaleDataDirectoryLock(t *testing.T) {
	m, data, _ := staleMgr(t, nil)
	pidFile := filepath.Join(data, "postmaster.pid")
	set := func(procs fakeProcs, text string) {
		m.procs = procs
		if err := os.WriteFile(pidFile, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		// the file is as old as the lock says
		if err := os.Chtimes(pidFile, lockTime, lockTime); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()

	// A live postmaster of this data directory: running, the file stays.
	set(fakeProcs{48: {Alive: true, Start: lockTime.Add(-time.Second), Cmdline: "postgres -D " + data, Cwd: data}}, lockText(48, data, lockTime))
	if up, err := m.Running(ctx, 1); err != nil || !up {
		t.Fatalf("a live postmaster: %v %v", up, err)
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Fatalf("the lock of a live postmaster was removed: %v", err)
	}

	// The pid belongs to a process that started later: not running, the file is gone.
	set(fakeProcs{48: {Alive: true, Start: lockTime.Add(time.Hour), Cmdline: "postgres: logger "}}, lockText(48, data, lockTime))
	if up, err := m.Running(ctx, 1); err != nil || up {
		t.Fatalf("a reused pid: %v %v", up, err)
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("the stale lock stayed: %v", err)
	}

	// A file that is not a whole lock is never touched (the fake pg_ctl of other tests writes "1").
	set(fakeProcs{1: {Alive: true, Cmdline: "/sbin/init"}}, "1")
	if up, err := m.Running(ctx, 1); err != nil || !up {
		t.Fatalf("a short file: %v %v", up, err)
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Fatalf("a short file was removed: %v", err)
	}
}

func TestStaleSocketLocksAreRemovedAndLiveOnesKept(t *testing.T) {
	m, data, sock := staleMgr(t, nil)
	lock := filepath.Join(sock, ".s.PGSQL.5432.lock")
	sockFile := filepath.Join(sock, ".s.PGSQL.5432")
	other := filepath.Join(sock, "other-file")
	write := func(procs fakeProcs, pid int) {
		m.procs = procs
		for _, p := range []string{sockFile, other} {
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(lock, []byte(lockText(pid, data, lockTime)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(lock, lockTime, lockTime); err != nil {
			t.Fatal(err)
		}
	}

	// The case of issue 65: pid 48 is alive and unrelated, a PostgreSQL process of the new life.
	write(fakeProcs{48: {Alive: true, Start: lockTime.Add(2 * time.Hour), Cmdline: "postgres: logger ", Cwd: data}}, 48)
	m.clearStaleSocketLocks(sock)
	for _, p := range []string{lock, sockFile} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s stayed: %v", p, err)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a file that is no lock was removed: %v", err)
	}

	// A live postmaster of this data directory holds the lock: refused by PostgreSQL, and not touched here.
	write(fakeProcs{48: {Alive: true, Start: lockTime.Add(-time.Minute), Cmdline: "postgres -D " + data, Cwd: data}}, 48)
	m.clearStaleSocketLocks(sock)
	for _, p := range []string{lock, sockFile} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s of a live postmaster was removed: %v", p, err)
		}
	}

	// A dead process: left to PostgreSQL (it checks the shared memory and removes the lock itself).
	write(fakeProcs{}, 48)
	m.clearStaleSocketLocks(sock)
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("the lock of a dead process was removed here: %v", err)
	}
}

// A lock that names another data directory (two instances that share a socket path) held by a live postmaster of that directory is a real clash: it stays,
// and PostgreSQL refuses the second instance.
func TestALiveLockOfAnotherDataDirectoryStays(t *testing.T) {
	ours, theirs := t.TempDir(), t.TempDir()
	l := lockFile{pid: 48, dataDir: theirs, start: lockTime}
	live := fakeProcs{48: {Alive: true, Start: lockTime.Add(-time.Minute), Cmdline: "postgres -D " + theirs, Cwd: theirs}}
	if got := staleLockReason(l, lockTime, live); got != "" {
		t.Fatalf("robbed a live postmaster of %s while starting %s: %q", theirs, ours, got)
	}
}
