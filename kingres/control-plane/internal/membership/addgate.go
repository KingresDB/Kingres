// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// addGate lets one server.add task at a time work between the preparation of the instance and the record of the server. Every add task runs in its own goroutine (Ops.StartTask), and
// the peer list of an add is the active servers plus the one being added: two adds that overlapped each created their instance, and applied the trust rules, from a list that held the
// other new server in neither, and the last trust request of the primary replaced the list of the one before. A server that is added after another one is recorded sees it as active.
//
// The holder is a task id. A step of the holder takes the gate again at once; a task that is no longer pending or running (failed, canceled, paused, gone) does not keep it. The gate is
// in memory: a leader that takes over starts the tasks again and they take turns again.
type addGate struct {
	mu     sync.Mutex
	holder int64
	// live is the seam of the tests: it says whether a task still works (nil: ask the task engine).
	live func(ctx context.Context, id int64) bool
}

// addGateWait is how often a task that waits for its turn asks again.
const addGateWait = 250 * time.Millisecond

// takeAddTurn waits until the task may work on the add and takes the gate for it.
func (m *Manager) takeAddTurn(ctx context.Context, id int64) error {
	for {
		g := &m.addGate
		g.mu.Lock()
		h := g.holder
		if h == 0 || h == id || !m.addTaskLive(ctx, h) {
			g.holder = id
			g.mu.Unlock()
			return nil
		}
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(addGateWait):
		}
	}
}

// releaseAddTurn gives the gate back when the task holds it.
func (m *Manager) releaseAddTurn(id int64) {
	m.addGate.mu.Lock()
	if m.addGate.holder == id {
		m.addGate.holder = 0
	}
	m.addGate.mu.Unlock()
}

// addTaskLive says whether the holder task still works. When it cannot be read it counts as working: the next ask decides.
func (m *Manager) addTaskLive(ctx context.Context, id int64) bool {
	if m.addGate.live != nil {
		return m.addGate.live(ctx, id)
	}
	if m.Ops == nil || m.Ops.Engine() == nil {
		return false
	}
	t, err := m.Ops.Engine().Get(ctx, id)
	if err != nil {
		return ctx.Err() == nil && !errors.Is(err, task.ErrNotFound)
	}
	return t.State == task.Pending || t.State == task.Running
}

// inAddTurn runs a step of server.add while the task has its turn; the last step of the turn (release) gives the turn up when it has run.
func (m *Manager) inAddTurn(step func(context.Context, *task.Env) error, release ...bool) func(context.Context, *task.Env) error {
	return func(ctx context.Context, env *task.Env) error {
		if err := m.takeAddTurn(ctx, env.Task.ID); err != nil {
			return err
		}
		err := step(ctx, env)
		if err == nil && len(release) > 0 && release[0] {
			m.releaseAddTurn(env.Task.ID)
		}
		return err
	}
}
