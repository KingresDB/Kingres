// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task

// ForceState sets the state of a task of the memory store without the checks of the engine (the exclusion tests of phase 23 move a task to paused or to an end state, as
// the database tests do with an UPDATE).
func (m *MemStore) ForceState(id int64, s State) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.tasks[id]; ok {
		t.State = s
	}
}
