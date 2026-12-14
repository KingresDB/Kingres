// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"bytes"
	"errors"
	"net"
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
// (a container restart, a reboot) the id in a lock file that survived on a volume can belong to any new process, and the instance then never starts. This file
// is the check that kingresd makes before it starts an instance it knows is not running (and before it believes pg_ctl status, which asks the same kill): it
// removes a lock only when it has proved that its process is not a postmaster of this data directory, and never when it cannot tell.
//
// A lock is touched only if ALL of these hold (see the ADR on stale lock files, decision 1):
//
//   - it is a complete lock: a process id above 1, an absolute data directory and a start time, as PostgreSQL writes them;
//   - its process is alive (a dead one is left to PostgreSQL, which checks the shared memory of the old postmaster and removes the file itself);
//   - THE VETO PASSES: the postmaster.pid of the instance (and of the data directory the lock names) names a System V shared memory segment, and no process
//     is attached to that segment. A segment with attached processes means that backends of a postmaster still run (the postmaster itself may be a zombie,
//     and the process id may mean something else here, as when the lock was written in another process id namespace), and then nothing is removed whatever
//     the process id says. Where a named segment cannot be looked up (no /proc/sysvipc/shm), or the line cannot be understood, the veto stands;
//   - one proof holds, and a proof counts only when what it reads could be read:
//     (a) the process is a zombie (it is not running a postmaster; backends it left behind were caught by the veto);
//     (b) its program is known and is not PostgreSQL (/proc/<pid>/exe resolves to a file that is not postgres or postmaster; where the link cannot be read,
//     a command line that names no PostgreSQL);
//     (c) its working directory is not the data directory that the lock names, compared by device and inode (every process of a postmaster keeps the data
//     directory as its working directory; a live postmaster of another data directory that holds a socket is therefore never robbed of its lock). Both
//     directories must be readable; a path string is never compared.
//
// There is no proof by time. "The process started after the lock was written" rests on the boot time, which moves with every step of the clock (an NTP step
// after a resume, a board without a clock), and would then take a genuine postmaster for a stranger.
//
// What this does not do: it cannot tell a lock written in another process id namespace on a volume that two RUNNING containers share (a process id there
// names an unrelated process here, and the segment is in an IPC namespace we cannot see). A data volume must never be shared by two containers or hosts that
// run PostgreSQL; PostgreSQL does not protect that case either. Where /proc cannot be read (Windows, a mount that hides it) nothing is known and nothing is
// removed.

// procInfo is what is known about a process.
type procInfo struct {
	// Alive is false when there is no such process.
	Alive bool
	// Zombie says the process has ended and waits to be reaped.
	Zombie bool
	// Exe is the file the process runs (the target of /proc/<pid>/exe); empty when it cannot be read.
	Exe string
	// Cmdline is the command line with the arguments joined by a space; empty when unknown.
	Cmdline string
	// Cwd is the working directory as a test reader knows it; the real reader leaves it empty and compares inodes in SameCwd.
	Cwd string
}

// procView reads processes. The default reads /proc; tests give another.
type procView interface {
	// Info returns what is known of pid; an error says that nothing can be known (no /proc).
	Info(pid int) (procInfo, error)
	// SameCwd tells whether the working directory of pid is the directory dir, by device and inode. known is false when either side cannot be looked at.
	SameCwd(pid int, dir string) (same, known bool)
}

// shmView looks up System V shared memory segments (/proc/sysvipc/shm of this IPC namespace); tests give another.
type shmView interface {
	// Attached tells whether any process is attached to the segment with the key and the id. A segment that does not exist is not attached. An error
	// says that it cannot be known.
	Attached(key, id uint64) (bool, error)
}

// lockFile is a postmaster.pid or a socket lock file as PostgreSQL's CreateLockFile writes it.
type lockFile struct {
	pid     int
	dataDir string
	port    string // the fourth line; empty when absent
	sockDir string // the fifth line (the first socket directory); empty when absent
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
	l := lockFile{pid: pid, dataDir: data, port: strings.TrimSpace(lines[3])}
	if len(lines) > 4 {
		l.sockDir = strings.TrimSpace(lines[4])
	}
	return l, true
}

// socketProbeTimeout is how long the liveness test waits for a connection to a socket.
const socketProbeTimeout = 500 * time.Millisecond

// liveSocket is the test across namespaces (M1 of the second review): a postmaster that runs in another process id or IPC namespace, but whose socket
// directory is visible here (a shared volume), accepts a connection on <socket dir>/.s.PGSQL.<port>, whatever the process id of its lock means here. Only a
// connection that is accepted counts: a refusal, a missing socket, a bad path or a timeout say nothing.
func (m *Manager) liveSocket(l lockFile) bool {
	if l.port == "" || l.sockDir == "" || !(strings.HasPrefix(l.sockDir, "/") || filepath.IsAbs(l.sockDir)) {
		return false
	}
	if n, err := strconv.Atoi(l.port); err != nil || n <= 0 || n > 65535 {
		return false
	}
	path := filepath.Join(l.sockDir, ".s.PGSQL."+l.port)
	if m.sockProbe != nil {
		return m.sockProbe(path)
	}
	c, err := net.DialTimeout("unix", path, socketProbeTimeout)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// shmKey is the shared memory segment that postmaster.pid names on its seventh line ("%9lu %9lu": key and id).
type shmKey struct {
	none    bool // no segment is named (the line is empty or "0 0", or there is no postmaster.pid)
	unknown bool // the file or the line cannot be understood
	key, id uint64
}

// readShmKey reads the segment that the postmaster.pid in dataDir names.
func readShmKey(dataDir string) shmKey {
	b, err := os.ReadFile(filepath.Join(dataDir, "postmaster.pid")) //nolint:gosec // a lock file in a data directory
	if errors.Is(err, os.ErrNotExist) {
		return shmKey{none: true} // no postmaster.pid: no postmaster of this directory holds a segment
	}
	if err != nil {
		return shmKey{unknown: true}
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r", ""), "\n")
	if len(lines) < 7 {
		return shmKey{unknown: true} // cut off: not understood
	}
	f := strings.Fields(lines[6])
	switch len(f) {
	case 0:
		return shmKey{none: true} // the postmaster has not made its segment yet
	case 2:
		k, e1 := strconv.ParseUint(f[0], 10, 64)
		i, e2 := strconv.ParseUint(f[1], 10, 64)
		if e1 != nil || e2 != nil {
			return shmKey{unknown: true}
		}
		if k == 0 && i == 0 {
			return shmKey{none: true}
		}
		return shmKey{key: k, id: i}
	}
	return shmKey{unknown: true}
}

// vetoStaleRemoval returns the reason why nothing may be removed for this lock ("" when the veto passes): the postmaster.pid of the instance's own data
// directory and of the data directory that the lock names must not name a shared memory segment that processes are attached to, and a segment that is named
// must be possible to look up.
func (m *Manager) vetoStaleRemoval(ownData string, l lockFile) string {
	if m.liveSocket(l) {
		return "a postmaster accepts connections on the socket " + filepath.Join(l.sockDir, ".s.PGSQL."+l.port) + " (it may run in another namespace)"
	}
	dirs := []string{ownData}
	if l.dataDir != "" && filepath.Clean(l.dataDir) != filepath.Clean(ownData) {
		// The data directory of another instance that cannot be seen here belongs to a postmaster of another mount namespace: its shared memory cannot be asked.
		if _, err := os.Stat(l.dataDir); err != nil {
			return "the data directory named by the lock is not visible here"
		}
		dirs = append(dirs, l.dataDir)
	}
	for _, d := range dirs {
		k := readShmKey(d)
		pidFile := filepath.Join(d, "postmaster.pid")
		if k.unknown {
			return "the shared memory line of " + pidFile + " cannot be read"
		}
		if k.none {
			continue
		}
		attached, err := m.shmView().Attached(k.key, k.id)
		if err != nil {
			return "the shared memory segment of " + pidFile + " cannot be looked up: " + err.Error()
		}
		if attached {
			return "processes are attached to the shared memory segment of " + pidFile + " (a postmaster of it still has backends)"
		}
	}
	return ""
}

// notPostgres says that the process is known to run a program that is not PostgreSQL.
func notPostgres(i procInfo) bool {
	if i.Exe != "" {
		b := filepath.Base(strings.TrimSuffix(i.Exe, " (deleted)"))
		return b != "postgres" && b != "postmaster"
	}
	if i.Cmdline != "" {
		c := strings.ToLower(i.Cmdline)
		return !strings.Contains(c, "postgres") && !strings.Contains(c, "postmaster")
	}
	return false
}

// staleProof says why the lock cannot belong to a live postmaster of the data directory it names, and "" when nothing is proved (the process is dead, or it
// may be the postmaster, or what is needed cannot be read). It does not look at the shared memory: the caller does that (vetoStaleRemoval).
func staleProof(l lockFile, pv procView) string {
	info, err := pv.Info(l.pid)
	if err != nil || !info.Alive {
		return "" // unknown, or dead: PostgreSQL decides (it checks the shared memory of a dead postmaster)
	}
	p := "the process " + strconv.Itoa(l.pid)
	if info.Zombie {
		return p + " is a zombie"
	}
	if notPostgres(info) {
		return p + " is not PostgreSQL"
	}
	if same, known := pv.SameCwd(l.pid, l.dataDir); known && !same {
		return p + " works in another directory than the data directory of the lock"
	}
	return ""
}

// removeIfStale removes the lock file at path when the process of it is proved not to be a postmaster of the data directory and the veto passes. ownData is the
// data directory of the instance. The file is read again just before the removal and must be the same, so that a lock that a starting postmaster wrote in
// between is not removed. It returns whether it removed the file.
func (m *Manager) removeIfStale(path, ownData string) bool {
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
	reason := staleProof(l, m.procView())
	if reason == "" {
		return false
	}
	if veto := m.vetoStaleRemoval(ownData, l); veto != "" {
		m.log.Warn("a lock file of PostgreSQL names a process that does not look like its postmaster, but it is left alone", "file", path, "proof", reason, "veto", veto)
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

func (m *Manager) shmView() shmView {
	if m.shm != nil {
		return m.shm
	}
	return defaultShmView{}
}

// clearStaleDataLock removes postmaster.pid of instance id when it is stale; true when it did. pg_ctl status answers "running" for any live process id.
func (m *Manager) clearStaleDataLock(id int) bool {
	data, err := m.DataDir(id)
	if err != nil {
		return false
	}
	path := filepath.Join(data, "postmaster.pid")
	// A lock whose process is a zombie is the trace of a postmaster that was killed and not reaped: removing it must not hide the crash from the supervisor (crashed.go).
	zombie := false
	if b, rerr := os.ReadFile(path); rerr == nil { //nolint:gosec // a lock file in a data directory
		if l, ok := parseLock(b); ok {
			if info, perr := m.procView().Info(l.pid); perr == nil && info.Alive && info.Zombie {
				zombie = true
			}
		}
	}
	removed := m.removeIfStale(path, data)
	if removed && zombie {
		m.noteCrash(id)
	}
	return removed
}

// clearStaleSocketLocks removes the stale socket lock files (and the sockets of them) in the socket directory of an instance whose data directory is data.
// Called for an instance that is not running, before it starts.
func (m *Manager) clearStaleSocketLocks(sock, data string) {
	locks, err := filepath.Glob(filepath.Join(sock, ".s.PGSQL.*.lock"))
	if err != nil {
		return
	}
	for _, p := range locks {
		if m.removeIfStale(p, data) {
			_ = os.Remove(strings.TrimSuffix(p, ".lock"))
		}
	}
}
