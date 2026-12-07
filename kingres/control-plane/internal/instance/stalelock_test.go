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

// fakeProcs is a procView with a table of processes. Its working directory is the string Cwd (empty: not readable).
type fakeProcs map[int]procInfo

func (f fakeProcs) Info(pid int) (procInfo, error) {
	if pid == -1 {
		return procInfo{}, errors.New("no /proc")
	}
	return f[pid], nil // a pid that is not in the table is dead
}

func (f fakeProcs) SameCwd(pid int, dir string) (bool, bool) {
	c := f[pid].Cwd
	if c == "" {
		return false, false
	}
	return c == dir, true
}

// fakeShm is a shmView: the segments that exist, by id, with the number of processes attached; err makes every look-up fail.
type fakeShm struct {
	attached map[uint64]int
	err      error
}

func (f fakeShm) Attached(_, id uint64) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.attached[id] > 0, nil
}

var lockTime = time.Unix(1_700_000_000, 0)

const (
	shmLine = "  1234 5678" // the segment lockText names: key 1234, id 5678
	shmID   = 5678
)

// lockText is a lock file as PostgreSQL writes it (postmaster.pid has more lines; the first three are what is read).
func lockText(pid int, data string, start time.Time) string {
	return lockTextShm(pid, data, start, shmLine)
}

func lockTextShm(pid int, data string, start time.Time, shm string) string {
	return strconv.Itoa(pid) + "\n" + data + "\n" + strconv.FormatInt(start.Unix(), 10) + "\n5432\n/sock\n*\n" + shm + "\nready   \n"
}

func TestParseLockNeedsAWholeFile(t *testing.T) {
	d := filepath.ToSlash(t.TempDir())
	l, ok := parseLock([]byte(lockText(48, d, lockTime)))
	if !ok || l.pid != 48 || l.dataDir != d {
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

// Every proof, and every case that proves nothing. Nothing here depends on a time: there is no proof by time (a step of the clock moves the boot time).
func TestStaleProofs(t *testing.T) {
	data := t.TempDir()
	other := t.TempDir()
	l := lockFile{pid: 48, dataDir: data}
	cases := []struct {
		name  string
		info  procInfo
		stale bool
	}{
		{"dead", procInfo{}, false},
		{"zombie", procInfo{Alive: true, Zombie: true}, true},
		{"a logger of another instance (the case of issue 65)", procInfo{Alive: true, Exe: "/opt/kingres/bin/postgres", Cmdline: "postgres: logger ", Cwd: other}, true},
		{"another program by its exe", procInfo{Alive: true, Exe: "/usr/sbin/cron", Cmdline: "/usr/sbin/cron -f", Cwd: data}, true},
		{"another program, exe deleted", procInfo{Alive: true, Exe: "/usr/sbin/cron (deleted)"}, true},
		{"postgres whose binary was replaced", procInfo{Alive: true, Exe: "/opt/kingres/bin/postgres (deleted)", Cwd: data}, false},
		{"exe unreadable, the command line says no PostgreSQL", procInfo{Alive: true, Cmdline: "/usr/sbin/cron -f"}, true},
		{"exe unreadable, the command line is PostgreSQL", procInfo{Alive: true, Cmdline: "postgres -D " + data, Cwd: data}, false},
		{"exe and command line unreadable", procInfo{Alive: true}, false},
		{"a program named like postgres in another directory", procInfo{Alive: true, Exe: "/usr/bin/postgres", Cwd: other}, true},
		{"the postmaster itself", procInfo{Alive: true, Exe: "/opt/kingres/bin/postgres", Cmdline: "/opt/kingres/bin/postgres -D " + data, Cwd: data}, false},
		{"the postmaster, working directory unreadable", procInfo{Alive: true, Exe: "/opt/kingres/bin/postgres", Cmdline: "postgres -D " + data}, false},
	}
	for _, c := range cases {
		got := staleProof(l, fakeProcs{48: c.info})
		if (got != "") != c.stale {
			t.Errorf("%s: reason %q, want stale=%v", c.name, got, c.stale)
		}
	}
	if got := staleProof(l, fakeProcs{-1: {}}); got != "" {
		t.Errorf("no /proc must prove nothing: %q", got)
	}
	l.pid = -1
	if got := staleProof(l, fakeProcs{}); got != "" {
		t.Errorf("an unreadable /proc removed a lock: %q", got)
	}
}

// staleMgr is a Manager over a fake pg_ctl whose status says "running" (exit 0), as it does for any live process id.
func staleMgr(t *testing.T, procs fakeProcs, shm fakeShm) (*Manager, string, string) {
	t.Helper()
	m := fakeManager(t)
	m.procs = procs
	m.shm = shm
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

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestRunningIgnoresAStaleDataDirectoryLock(t *testing.T) {
	m, data, _ := staleMgr(t, nil, fakeShm{})
	pidFile := filepath.Join(data, "postmaster.pid")
	set := func(procs fakeProcs, text string) {
		m.procs = procs
		if err := os.WriteFile(pidFile, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(pidFile, lockTime, lockTime); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()

	// A live postmaster of this data directory: running, the file stays, whatever the age of the file says (the clock-step case: there is no time proof, so a
	// lock that is far older or newer than the process cannot take it for a stranger).
	for _, written := range []time.Time{lockTime, time.Now().Add(-10 * 365 * 24 * time.Hour), time.Now().Add(24 * time.Hour)} {
		set(fakeProcs{48: {Alive: true, Exe: "/opt/kingres/bin/postgres", Cmdline: "postgres -D " + data, Cwd: data}}, lockText(48, data, written))
		if up, err := m.Running(ctx, 1); err != nil || !up {
			t.Fatalf("a live postmaster, lock written %v: %v %v", written, up, err)
		}
		if !exists(pidFile) {
			t.Fatalf("the lock of a live postmaster, written %v, was removed", written)
		}
	}

	// The pid belongs to a logger of another instance: not running, the file is gone.
	set(fakeProcs{48: {Alive: true, Exe: "/opt/kingres/bin/postgres", Cmdline: "postgres: logger ", Cwd: "/other/pgdata"}}, lockText(48, data, lockTime))
	if up, err := m.Running(ctx, 1); err != nil || up {
		t.Fatalf("a reused pid: %v %v", up, err)
	}
	if exists(pidFile) {
		t.Fatal("the stale lock stayed")
	}

	// A file that is not a whole lock is never touched (the fake pg_ctl of other tests writes "1").
	set(fakeProcs{1: {Alive: true, Cmdline: "/sbin/init"}}, "1")
	if up, err := m.Running(ctx, 1); err != nil || !up {
		t.Fatalf("a short file: %v %v", up, err)
	}
	if !exists(pidFile) {
		t.Fatal("a short file was removed")
	}
}

func TestStaleSocketLocksAreRemovedAndLiveOnesKept(t *testing.T) {
	m, data, sock := staleMgr(t, nil, fakeShm{})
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
	}

	// The case of issue 65: pid 48 is alive and unrelated, a PostgreSQL logger of another instance.
	write(fakeProcs{48: {Alive: true, Exe: "/opt/kingres/bin/postgres", Cmdline: "postgres: logger ", Cwd: "/other/pgdata"}}, 48)
	m.clearStaleSocketLocks(sock, data)
	for _, p := range []string{lock, sockFile} {
		if exists(p) {
			t.Errorf("%s stayed", p)
		}
	}
	if !exists(other) {
		t.Error("a file that is no lock was removed")
	}

	// A live postmaster of this data directory holds the lock: refused by PostgreSQL, and not touched here.
	write(fakeProcs{48: {Alive: true, Exe: "/opt/kingres/bin/postgres", Cmdline: "postgres -D " + data, Cwd: data}}, 48)
	m.clearStaleSocketLocks(sock, data)
	for _, p := range []string{lock, sockFile} {
		if !exists(p) {
			t.Errorf("%s of a live postmaster was removed", p)
		}
	}

	// A dead process: left to PostgreSQL (it checks the shared memory and removes the lock itself).
	write(fakeProcs{}, 48)
	m.clearStaleSocketLocks(sock, data)
	if !exists(lock) {
		t.Error("the lock of a dead process was removed here")
	}
}

// A lock that names another data directory (two instances that share a socket path) held by a live postmaster of that directory is a real clash: it stays,
// and PostgreSQL refuses the second instance.
func TestALiveLockOfAnotherDataDirectoryStays(t *testing.T) {
	theirs := t.TempDir()
	l := lockFile{pid: 48, dataDir: theirs}
	live := fakeProcs{48: {Alive: true, Exe: "/opt/kingres/bin/postgres", Cmdline: "postgres -D " + theirs, Cwd: theirs}}
	if got := staleProof(l, live); got != "" {
		t.Fatalf("robbed a live postmaster of %s: %q", theirs, got)
	}
}

// The veto: a stale-looking lock is kept whenever the shared memory segment named by postmaster.pid has processes attached, cannot be looked up, or the line
// cannot be understood. The three namespace cases of the review are here: a postmaster of another process id namespace (its pid names an unrelated program
// here), a zombie postmaster whose backends live, and a segment that cannot be asked.
func TestTheVetoKeepsTheLocksOfAPostmasterThatMayStillRun(t *testing.T) {
	unrelated := fakeProcs{48: {Alive: true, Exe: "/usr/bin/sleep", Cmdline: "sleep 600"}}
	zombie := fakeProcs{48: {Alive: true, Zombie: true}}
	logger := fakeProcs{48: {Alive: true, Exe: "/opt/kingres/bin/postgres", Cmdline: "postgres: logger ", Cwd: "/other/pgdata"}}

	cases := []struct {
		name    string
		procs   fakeProcs
		shm     fakeShm
		pidLine string // seventh line of the own postmaster.pid; "-" means no postmaster.pid at all, "cut" a file cut off before it
		removed bool
	}{
		{"unrelated program, segment with attached processes (a postmaster of another pid namespace)", unrelated, fakeShm{attached: map[uint64]int{shmID: 4}}, shmLine, false},
		{"zombie postmaster, backends attached (M1)", zombie, fakeShm{attached: map[uint64]int{shmID: 3}}, shmLine, false},
		{"logger of another instance, segment attached", logger, fakeShm{attached: map[uint64]int{shmID: 1}}, shmLine, false},
		{"unrelated program, segment exists, nobody attached", unrelated, fakeShm{attached: map[uint64]int{shmID: 0}}, shmLine, true},
		{"unrelated program, segment gone", unrelated, fakeShm{}, shmLine, true},
		{"logger of another instance, segment gone (the reporter's case)", logger, fakeShm{}, shmLine, true},
		{"zombie, nobody attached", zombie, fakeShm{}, shmLine, true},
		{"the segment cannot be looked up", unrelated, fakeShm{err: errors.New("no /proc/sysvipc/shm")}, shmLine, false},
		{"the shared memory line is not understood", unrelated, fakeShm{}, "garbage in here now", false},
		{"the file is cut off before the line", unrelated, fakeShm{}, "cut", false},
		{"no segment named (0 0)", unrelated, fakeShm{err: errors.New("unused")}, "         0         0", true},
		{"no segment yet (empty line)", unrelated, fakeShm{err: errors.New("unused")}, "", true},
		{"no postmaster.pid of the instance (the socket lock alone is left)", unrelated, fakeShm{err: errors.New("unused")}, "-", true},
	}
	for _, c := range cases {
		m, data, sock := staleMgr(t, c.procs, c.shm)
		lock := filepath.Join(sock, ".s.PGSQL.5432.lock")
		if err := os.WriteFile(lock, []byte(lockText(48, data, lockTime)), 0o600); err != nil {
			t.Fatal(err)
		}
		pidFile := filepath.Join(data, "postmaster.pid")
		switch c.pidLine {
		case "-":
		case "cut":
			if err := os.WriteFile(pidFile, []byte("999\n"+data+"\n1700000000\n5432\n/sock\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		default:
			if err := os.WriteFile(pidFile, []byte(lockTextShm(999, data, lockTime, c.pidLine)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		m.clearStaleSocketLocks(sock, data)
		if got := !exists(lock); got != c.removed {
			t.Errorf("%s: socket lock removed=%v, want %v", c.name, got, c.removed)
		}
	}

	// The data-directory lock itself, with a zombie postmaster whose backends live: stays, and the instance counts as running (pg_ctl says so).
	m, data, _ := staleMgr(t, zombie, fakeShm{attached: map[uint64]int{shmID: 2}})
	pidFile := filepath.Join(data, "postmaster.pid")
	if err := os.WriteFile(pidFile, []byte(lockText(48, data, lockTime)), 0o600); err != nil {
		t.Fatal(err)
	}
	if up, err := m.Running(context.Background(), 1); err != nil || !up || !exists(pidFile) {
		t.Fatalf("zombie with backends: up=%v err=%v exists=%v", up, err, exists(pidFile))
	}

	// The lock names another data directory whose postmaster.pid has attached processes: the veto looks there too.
	m, data, sock := staleMgr(t, unrelated, fakeShm{attached: map[uint64]int{9999: 2}})
	theirs := t.TempDir()
	if err := os.WriteFile(filepath.Join(theirs, "postmaster.pid"), []byte(lockTextShm(48, theirs, lockTime, "  1 9999")), 0o600); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(sock, ".s.PGSQL.5432.lock")
	if err := os.WriteFile(lock, []byte(lockText(48, theirs, lockTime)), 0o600); err != nil {
		t.Fatal(err)
	}
	m.clearStaleSocketLocks(sock, data)
	if !exists(lock) {
		t.Error("the segment of the data directory named by the lock was not looked at")
	}
}

// A lock is kept when the file changes between the proof and the removal (a postmaster that starts and writes it).
func TestTheLockIsReadAgainBeforeItIsRemoved(t *testing.T) {
	m, data, sock := staleMgr(t, nil, fakeShm{})
	lock := filepath.Join(sock, ".s.PGSQL.5432.lock")
	if err := os.WriteFile(lock, []byte(lockText(48, data, lockTime)), 0o600); err != nil {
		t.Fatal(err)
	}
	m.procs = changingProcs{path: lock, replace: lockText(77, data, lockTime), fakeProcs: fakeProcs{48: {Alive: true, Zombie: true}}}
	m.clearStaleSocketLocks(sock, data)
	if !exists(lock) {
		t.Error("a lock that changed after the proof was removed")
	}
}

// changingProcs rewrites a file when the process is first looked at, as a postmaster that starts at that moment would.
type changingProcs struct {
	fakeProcs
	path, replace string
}

func (c changingProcs) Info(pid int) (procInfo, error) {
	_ = os.WriteFile(c.path, []byte(c.replace), 0o600)
	return c.fakeProcs.Info(pid)
}

// lockTextSock is a lock file with the port and the socket directory of the lock chosen.
func lockTextSock(pid int, data, port, sock string) string {
	return strconv.Itoa(pid) + "\n" + data + "\n1700000000\n" + port + "\n" + sock + "\n*\n" + shmLine + "\nready   \n"
}

func TestParseLockReadsThePortAndTheSocketDirectory(t *testing.T) {
	d := filepath.ToSlash(t.TempDir())
	l, ok := parseLock([]byte(lockTextSock(48, d, "5433", "/run/pg")))
	if !ok || l.port != "5433" || l.sockDir != "/run/pg" {
		t.Fatalf("%+v %v", l, ok)
	}
	l, ok = parseLock([]byte("48\n" + d + "\n1700000000\n5432\n"))
	if !ok || l.port != "5432" || l.sockDir != "" {
		t.Fatalf("a lock without the socket line: %+v %v", l, ok)
	}
}

// M1: a postmaster that accepts connections on the socket named by the lock keeps everything, whatever the proofs say (it may run in another namespace).
func TestALiveSocketVetoesTheRemoval(t *testing.T) {
	unrelated := fakeProcs{48: {Alive: true, Exe: "/usr/bin/sleep", Cmdline: "sleep 600"}}
	for _, live := range []bool{true, false} {
		m, data, sock := staleMgr(t, unrelated, fakeShm{})
		var asked []string
		m.sockProbe = func(p string) bool { asked = append(asked, p); return live }
		lock := filepath.Join(sock, ".s.PGSQL.5432.lock")
		if err := os.WriteFile(lock, []byte(lockTextSock(48, data, "5432", "/some/sockdir")), 0o600); err != nil {
			t.Fatal(err)
		}
		m.clearStaleSocketLocks(sock, data)
		if got := !exists(lock); got == live {
			t.Errorf("live=%v: removed=%v", live, got)
		}
		if len(asked) != 1 || asked[0] != filepath.Join("/some/sockdir", ".s.PGSQL.5432") {
			t.Errorf("live=%v: probed %v", live, asked)
		}
	}
	// No port or a relative socket directory: nothing to ask, nothing learned.
	m, data, sock := staleMgr(t, unrelated, fakeShm{})
	m.sockProbe = func(string) bool { t.Error("probed without a valid port and directory"); return true }
	for _, text := range []string{lockTextSock(48, data, "", "/s"), lockTextSock(48, data, "x", "/s"), lockTextSock(48, data, "5432", "rel"), lockTextSock(48, data, "70000", "/s")} {
		lock := filepath.Join(sock, ".s.PGSQL.5432.lock")
		if err := os.WriteFile(lock, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		m.clearStaleSocketLocks(sock, data)
		if exists(lock) {
			t.Errorf("not removed: %q", text)
		}
	}
}

// M2: the data directory of another instance named by the lock must be visible here; if it is not, it is a postmaster of another mount namespace.
func TestADataDirectoryNotVisibleHereVetoes(t *testing.T) {
	unrelated := fakeProcs{48: {Alive: true, Exe: "/usr/bin/sleep", Cmdline: "sleep 600"}}
	visible := t.TempDir()
	for _, c := range []struct {
		name    string
		dir     string
		removed bool
	}{
		{"absent", filepath.Join(visible, "no-such-dir"), false},
		{"present", visible, true},
	} {
		m, data, sock := staleMgr(t, unrelated, fakeShm{})
		lock := filepath.Join(sock, ".s.PGSQL.5432.lock")
		if err := os.WriteFile(lock, []byte(lockText(48, filepath.ToSlash(c.dir), lockTime)), 0o600); err != nil {
			t.Fatal(err)
		}
		m.clearStaleSocketLocks(sock, data)
		if got := !exists(lock); got != c.removed {
			t.Errorf("%s: removed=%v", c.name, got)
		}
	}
}
