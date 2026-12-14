// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"os"
	"path/filepath"
)

// Crashed says whether the postmaster of instance id ended without a shutdown: the lock file of its data directory (postmaster.pid) is whole and names a
// process that is gone or is a zombie, and pg_ctl status agrees that nothing runs. Every orderly end of a postmaster (a fast or an immediate shutdown, a
// failed start) removes the lock file, so a stop that an operator, a fence, a failover or the watchdog made never shows as a crash; a postmaster that was
// killed (SIGKILL, the out-of-memory killer, a lost container process) leaves the file. An instance that is only down (no lock file), a lock whose process
// is alive (a running or a stopping postmaster, or a process id that something else uses now: that case belongs to the stale lock proof of stalelock.go) and a
// system without /proc are not crashed. The answer reads the disk and the process table and changes nothing.
func (m *Manager) Crashed(ctx context.Context, id int) (bool, error) {
	if _, err := m.Managed(id); err != nil {
		return false, err
	}
	if m.crashNoted(id) {
		// Somebody else cleared the lock of a zombie postmaster (Running does) before this look: the crash is remembered until the instance runs or is stopped.
		up, err := m.Running(ctx, id)
		if err != nil || up {
			if err == nil {
				m.clearCrash(id)
			}
			return false, err
		}
		return true, nil
	}
	data, err := m.DataDir(id)
	if err != nil {
		return false, err
	}
	b, err := os.ReadFile(filepath.Join(data, "postmaster.pid")) //nolint:gosec // path below the manager root
	if err != nil {
		return false, nil // no lock file: an orderly end, or never started
	}
	l, ok := parseLock(b)
	if !ok {
		return false, nil // not a whole lock: PostgreSQL is writing it, or somebody else wrote it; nothing is judged on it
	}
	info, perr := m.procView().Info(l.pid)
	if perr != nil || (info.Alive && !info.Zombie) {
		return false, nil
	}
	up, err := m.Running(ctx, id)
	if err != nil || up {
		return false, err
	}
	return true, nil
}

// noteCrash remembers that the postmaster of instance id crashed although its lock file is gone now: Running removes the lock of a zombie postmaster (the
// normal trace of a SIGKILL where the process that adopted the orphan does not reap it), and any component may call Running before the supervisor looks.
// The note lives in memory until the instance is started or stopped (clearCrash).
func (m *Manager) noteCrash(id int) {
	m.crashMu.Lock()
	defer m.crashMu.Unlock()
	if m.crashNotes == nil {
		m.crashNotes = map[int]bool{}
	}
	m.crashNotes[id] = true
}

func (m *Manager) crashNoted(id int) bool {
	m.crashMu.Lock()
	defer m.crashMu.Unlock()
	return m.crashNotes[id]
}

func (m *Manager) clearCrash(id int) {
	m.crashMu.Lock()
	defer m.crashMu.Unlock()
	delete(m.crashNotes, id)
}
