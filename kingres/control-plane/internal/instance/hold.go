// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"os"
	"path/filepath"
	"sync"
)

// OperatorStoppedMarker is the file in the directory of an instance (next to the marker, outside the data directory) that says an operator stopped the instance on purpose
// (stopThisServerInstance). It is written by HoldStopped and removed by it and by every start of the instance, so a restart of kingresd does not forget the stop.
const OperatorStoppedMarker = "kingres-operator-stopped"

// holds are the instances that an operator stopped on purpose (stopThisServerInstance): the supervision of the standbys does not start them again until the operator
// starts them. The mark is kept in memory and in the file OperatorStoppedMarker, so a kingresd that is restarted still honours it. Every start of the instance clears it
// (a start by the operator, a failover, a promotion, a rebuild), and so does the removal or the new creation of the instance.
type holds struct {
	mu  sync.Mutex
	ids map[int]bool
}

func (m *Manager) holdFile(id int) string {
	dir, err := m.Dir(id)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, OperatorStoppedMarker)
}

// HoldStopped marks (on) or unmarks (off) the instance as stopped by an operator on purpose.
func (m *Manager) HoldStopped(id int, on bool) {
	m.held.mu.Lock()
	defer m.held.mu.Unlock()
	if on {
		if m.held.ids == nil {
			m.held.ids = map[int]bool{}
		}
		m.held.ids[id] = true
		if f := m.holdFile(id); f != "" && m.root != "" {
			if _, err := os.Stat(filepath.Dir(f)); err == nil {
				_ = writeAtomic(f, []byte("an operator stopped this instance on purpose\n"))
			}
		}
		return
	}
	delete(m.held.ids, id)
	if f := m.holdFile(id); f != "" && m.root != "" {
		_ = os.Remove(f) // a mark that stays on disk is read again by the next HeldStopped
	}
}

// HeldStopped says whether an operator stopped the instance on purpose and has not started it since (a mark that an earlier kingresd wrote counts).
func (m *Manager) HeldStopped(id int) bool {
	m.held.mu.Lock()
	defer m.held.mu.Unlock()
	if m.held.ids[id] {
		return true
	}
	if f := m.holdFile(id); f != "" && m.root != "" {
		if _, err := os.Lstat(f); err == nil {
			if m.held.ids == nil {
				m.held.ids = map[int]bool{}
			}
			m.held.ids[id] = true
			return true
		}
	}
	return false
}
