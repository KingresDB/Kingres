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
	// get is the seam of the tests: it reads a task (nil: ask the task engine).
	get func(ctx context.Context, id int64) (task.Task, error)
}

// addCleanupGrace bounds how long a failed add counts as working while its cleanup (OnFail) has not given the turn back: the engine records the failure before the hook runs.
const addCleanupGrace = 5 * time.Minute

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

// addTaskLive says whether the holder task still works: it is pending, running or paused, or it is a server.add that failed less than addCleanupGrace ago and has not given the turn
// back yet (the engine records a failure before its cleanup runs, and the cleanup rewrites the trust list). When the task cannot be read it counts as working: the next ask decides.
func (m *Manager) addTaskLive(ctx context.Context, id int64) bool {
	t, err := m.readTask(ctx, id)
	if err != nil {
		return ctx.Err() == nil && !errors.Is(err, task.ErrNotFound)
	}
	switch t.State {
	case task.Pending, task.Running, task.Paused:
		return true
	case task.Failed:
		return t.Kind == KindAdd && time.Since(t.UpdatedAt) < addCleanupGrace
	}
	return false
}

func (m *Manager) readTask(ctx context.Context, id int64) (task.Task, error) {
	if m.addGate.get != nil {
		return m.addGate.get(ctx, id)
	}
	if m.Ops == nil || m.Ops.Engine() == nil {
		return task.Task{}, task.ErrNotFound
	}
	return m.Ops.Engine().Get(ctx, id)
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
