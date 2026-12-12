// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// addGate lets one server.add task at a time work between the preparation of the instance and the record of the server. Every add task runs in its own goroutine (Ops.StartTask), and
// the peer list of an add is the active servers plus the one being added: two adds that overlapped each created their instance, and applied the trust rules, from a list that held the
// other new server in neither, and the last trust request of the primary replaced the list of the one before. A server that is added after another one is recorded sees it as active.
//
// The holder is a task id. A step of the holder takes the gate again at once. A holder keeps the gate while it is pending, running or paused, and a failed add keeps it until its cleanup
// (addFailed, which runs after the engine has recorded the failure) has given it back. A task that ended otherwise (done, canceled, gone) does not.
//
// The holder in memory is a cache of the task store: a server that is restarted, or that takes over the lead, finds the add tasks that are past their preparation and not yet recorded in
// the store (derivedHolder) and waits for them as well, and one of them goes on first when it asks (the lowest task id). Tasks that wait are served in the order of their task ids.
type addGate struct {
	mu      sync.Mutex
	holder  int64
	waiting map[int64]struct{}
	// get and list are the seams of the tests: they read a task and the tasks of the store (nil: ask the task engine).
	get  func(ctx context.Context, id int64) (task.Task, error)
	list func(ctx context.Context) ([]task.Task, error)
}

// addCleanupGrace bounds how long a failed add counts as working while its cleanup (OnFail) has not given the turn back: the engine records the failure before the hook runs.
const addCleanupGrace = 5 * time.Minute

// addGateWait is how often a task that waits for its turn asks again.
const addGateWait = 250 * time.Millisecond

// addGateWarnAfter is how long a task waits for its turn before the log says so (a variable for the tests).
var addGateWarnAfter = 10 * time.Minute

// The steps of server.add that bound the time of the turn: the preparation of the instance and the record of the server (addDefinition).
const (
	addStepPrepare = 1
	addStepRecord  = 5
)

// pastPrepare says whether the task is an active server.add that has prepared its instance and has not recorded the server yet: it holds the turn by its progress.
func pastPrepare(t task.Task) bool {
	if t.Kind != KindAdd || !t.State.Active() {
		return false
	}
	n := t.DoneSteps()
	return n > addStepPrepare && n <= addStepRecord
}

// takeAddTurn waits until the task may work on the add and takes the gate for it.
func (m *Manager) takeAddTurn(ctx context.Context, id int64) error {
	return m.waitAddTurn(ctx, id, nil)
}

// waitAddTurn is takeAddTurn that tells onWait (when set) which task it waits for, each time that task changes.
func (m *Manager) waitAddTurn(ctx context.Context, id int64, onWait func(by task.Task)) error {
	g := &m.addGate
	g.mu.Lock()
	if g.waiting == nil {
		g.waiting = map[int64]struct{}{}
	}
	g.waiting[id] = struct{}{}
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.waiting, id)
		g.mu.Unlock()
	}()
	var since time.Time
	var told int64
	warned := false
	for {
		by := m.turnBlocker(ctx, id)
		if by == 0 {
			return nil
		}
		if since.IsZero() {
			since = time.Now()
		}
		if by != told {
			told = by
			if onWait != nil {
				if bt, err := m.readTask(ctx, by); err == nil {
					onWait(bt)
				}
			}
		}
		if !warned && time.Since(since) > addGateWarnAfter {
			warned = true
			m.log().Warn("a server task has waited a long time for the turn of the server.add tasks", "task", id, "waitingFor", by, "waited", time.Since(since).Round(time.Second).String())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(addGateWait):
		}
	}
}

// turnBlocker returns the id of the task that keeps the task from its turn, or 0 after it has taken the gate for it.
func (m *Manager) turnBlocker(ctx context.Context, id int64) int64 {
	g := &m.addGate
	g.mu.Lock()
	h := g.holder
	g.mu.Unlock()
	if h == id {
		return 0
	}
	if h != 0 && m.addTaskLive(ctx, h) {
		return h
	}
	selfPast := false
	if self, err := m.readTask(ctx, id); err == nil {
		selfPast = pastPrepare(self)
	}
	d, derr := m.derivedHolder(ctx, id, selfPast)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.holder != h && g.holder != 0 && g.holder != id {
		return g.holder // somebody took it meanwhile
	}
	if derr != nil {
		return -1 // the store cannot be read: wait and ask again
	}
	if d != 0 {
		g.holder = d // the gate of a server that was restarted, or of a new leader, is rebuilt from the store
		return d
	}
	if !selfPast {
		// First come, first served: the lowest id among those that wait.
		for w := range g.waiting {
			if w < id {
				return w
			}
		}
	}
	g.holder = id
	return 0
}

// derivedHolder returns the task of the store, other than id, that is between its preparation and its record, and that must go on before the task. A task that is itself past its
// preparation only gives way to a lower id (two of them cannot be told apart otherwise, and both would wait for the other).
func (m *Manager) derivedHolder(ctx context.Context, id int64, selfPast bool) (int64, error) {
	var ts []task.Task
	switch {
	case m.addGate.list != nil:
		var err error
		if ts, err = m.addGate.list(ctx); err != nil {
			return 0, err
		}
	case m.Ops != nil && m.Ops.Engine() != nil:
		var err error
		if ts, err = m.Ops.Engine().List(ctx, 500); err != nil {
			return 0, err
		}
	}
	var low int64
	for _, t := range ts {
		if t.ID == id || !pastPrepare(t) || (selfPast && t.ID > id) {
			continue
		}
		if low == 0 || t.ID < low {
			low = t.ID
		}
	}
	return low, nil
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

// inAddTurn runs a step of server.add while the task has its turn; the last step of the turn (release) gives the turn up when it has run. A task that has to wait says so in its detail.
func (m *Manager) inAddTurn(step func(context.Context, *task.Env) error, release ...bool) func(context.Context, *task.Env) error {
	return func(ctx context.Context, env *task.Env) error {
		waited := false
		err := m.waitAddTurn(ctx, env.Task.ID, func(by task.Task) {
			waited = true
			_ = env.SetDetail(ctx, fmt.Sprintf("Waiting for %s of %s", by.Kind, by.SubjectID))
		})
		if err != nil {
			return err
		}
		if waited {
			_ = env.SetDetail(ctx, "")
		}
		err = step(ctx, env)
		if err == nil && len(release) > 0 && release[0] {
			m.releaseAddTurn(env.Task.ID)
		}
		return err
	}
}
