// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Stale lock files (issue 65).
//
// PostgreSQL refuses to start when the lock file of its data directory (postmaster.pid) or of its Unix socket (.s.PGSQL.<port>.lock) names a process that is
// alive: CreateLockFile asks kill(pid, 0) and nothing more, apart from the process itself, its parent and its grandparent. Where process ids start again
// (a container restart, a reboot) the id in a lock file that survived on a volume can belong to any new process, and the instance then never starts. The
// postmaster that wrote a lock is older than the lock, so a live process that STARTED AFTER the lock was written cannot be that postmaster. This file is the
// check that kingresd makes before it starts an instance it knows is not running (and before it believes pg_ctl status, which asks the same kill): it removes
// a lock only when it has proved that its process is not a postmaster of this data directory, and never when it cannot tell.
//
// The proofs, any one of which is enough (all of them need a complete lock file: the process id, the data directory and the start time, as PostgreSQL writes
// them; anything else is left to PostgreSQL):
//
//   - the process is a zombie (it is not running a postmaster);
//   - it started later than the postmaster of the lock did (the start time of the third line of the lock, or its modification time when that is older);
//   - it runs a program that is not PostgreSQL;
//   - its working directory is known and is not the data directory that the lock names (every process of a postmaster keeps its working
//     directory; a live postmaster of another data directory that holds a socket is therefore never robbed of its lock).
//
// A process that is dead is left alone: PostgreSQL itself then checks the shared memory of the old postmaster and removes the lock. Where /proc cannot be read
// (Windows, a mount that hides it) nothing is known and nothing is removed.

// startMargin is the slack on the start time of a process: /proc counts it in clock ticks from the boot, rounded to seconds, and the postmaster writes
// its start time a moment after the process began.
const startMargin = 3 * time.Second

// procInfo is what is known about a process.
type procInfo struct {
	// Alive is false when there is no such process.
	Alive bool
	// Zombie says the process has ended and waits to be reaped.
	Zombie bool
	// Start is the time the process started; the zero time when unknown.
	Start time.Time
	// Cmdline is the command line with the arguments joined by a space; empty when unknown.
	Cmdline string
	// Cwd is the working directory; empty when it cannot be read.
	Cwd string
}

// procView reads processes. The default reads /proc; tests give another.
type procView interface {
	// Info returns what is known of pid; an error says that nothing can be known (no /proc).
	Info(pid int) (procInfo, error)
}

// lockFile is a postmaster.pid or a socket lock file as PostgreSQL's CreateLockFile writes it.
type lockFile struct {
	pid     int
	dataDir string
	start   time.Time
}

// parseLock reads the first three lines. ok is false for a file that is not complete.
func parseLock(b []byte) (lockFile, bool) {
	lines := strings.Split(strings.ReplaceAll(string(b), "\r", ""), "\n")
	if len(lines) < 4 { // the third line ends with a newline, so a complete file splits into at least four parts
		return lockFile{}, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || pid <= 1 {
		return lockFile{}, false
	}
	data := strings.TrimSpace(lines[1])
	if data == "" || !(strings.HasPrefix(data, "/") || filepath.IsAbs(data)) {
		return lockFile{}, false
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(lines[2]), 10, 64)
	if err != nil || secs <= 0 {
		return lockFile{}, false
	}
	return lockFile{pid: pid, dataDir: data, start: time.Unix(secs, 0)}, true
}

// staleLockReason says why the lock cannot belong to a live postmaster, and "" when it may (or when that is not known). mtime is the time the file was
// last written.
func staleLockReason(l lockFile, mtime time.Time, pv procView) string {
	info, err := pv.Info(l.pid)
	if err != nil || !info.Alive {
		return "" // unknown, or dead: PostgreSQL decides (it checks the shared memory of a dead postmaster)
	}
	if info.Zombie {
		return "the process " + strconv.Itoa(l.pid) + " is a zombie"
	}
	ref := l.start
	if !mtime.IsZero() && mtime.Before(ref) {
		ref = mtime
	}
	if !info.Start.IsZero() && info.Start.After(ref.Add(startMargin)) {
		return "the process " + strconv.Itoa(l.pid) + " started at " + info.Start.UTC().Format(time.RFC3339) + ", after the lock was written at " + ref.UTC().Format(time.RFC3339)
	}
	if info.Cmdline != "" && !strings.Contains(info.Cmdline, "postgres") && !strings.Contains(info.Cmdline, "postmaster") {
		return "the process " + strconv.Itoa(l.pid) + " is not PostgreSQL"
	}
	if info.Cwd != "" && !sameDir(info.Cwd, l.dataDir) {
		return "the process " + strconv.Itoa(l.pid) + " works in another directory than the data directory of the lock"
	}
	return ""
}

// sameDir compares two directories after the links in them are resolved; a directory that cannot be resolved is taken to be the same (nothing is proved).
func sameDir(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return true
	}
	return filepath.Clean(ra) == filepath.Clean(rb)
}

// removeIfStale removes the lock file at path when staleLockReason proves it stale. The file is read again just before the removal and must be the same,
// so that a lock that a starting postmaster wrote in between is not removed. It returns whether it removed the file.
func (m *Manager) removeIfStale(path string) bool {
	b, err := os.ReadFile(path) //nolint:gosec // a lock file below the instance directory
	if err != nil {
		return false
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	l, ok := parseLock(b)
	if !ok {
		return false
	}
	reason := staleLockReason(l, st.ModTime(), m.procView())
	if reason == "" {
		return false
	}
	if again, err := os.ReadFile(path); err != nil || !bytes.Equal(again, b) { //nolint:gosec // same file
		return false
	}
	if err := os.Remove(path); err != nil {
		m.log.Warn("a stale lock file could not be removed", "file", path, "error", err)
		return false
	}
	m.log.Warn("removed a stale lock file of PostgreSQL: it names a process that is not the postmaster of this data directory", "file", path, "reason", reason)
	return true
}

func (m *Manager) procView() procView {
	if m.procs != nil {
		return m.procs
	}
	return defaultProcView{}
}

// clearStaleDataLock removes postmaster.pid of instance id when it is stale; true when it did. pg_ctl status answers "running" for any live process id.
func (m *Manager) clearStaleDataLock(id int) bool {
	data, err := m.DataDir(id)
	if err != nil {
		return false
	}
	return m.removeIfStale(filepath.Join(data, "postmaster.pid"))
}

// clearStaleSocketLocks removes the stale socket lock files (and the sockets of them) in the socket directory of instance id. Called for an instance that is
// not running, before it starts.
func (m *Manager) clearStaleSocketLocks(sock string) {
	locks, err := filepath.Glob(filepath.Join(sock, ".s.PGSQL.*.lock"))
	if err != nil {
		return
	}
	for _, p := range locks {
		if m.removeIfStale(p) {
			_ = os.Remove(strings.TrimSuffix(p, ".lock"))
		}
	}
}
