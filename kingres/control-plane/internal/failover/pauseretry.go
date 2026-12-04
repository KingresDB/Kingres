// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The repetition of a failover that paused only because a node could not be reached (ADR 0061). A step that ends in such a pause returns a PauseError with
// Transient set (transientCause); the engine records the pause with task.TransientPausePrefix; this loop, on the manager leader, resumes the task with a
// bounded backoff and gives up after a number of tries or a time window, when it raises the alert again and leaves the task paused for the operator. Every other
// pause stays as it is, and the operator's own resume (the repeated request) always works, also while the loop is counting.

// PauseRetry defaults.
const (
	// DefaultPauseRetryFirst is how long a transient pause stands before the first repetition: a connection that was just lost is given a moment.
	DefaultPauseRetryFirst = 30 * time.Second
	// DefaultPauseRetryMax caps the delay between repetitions (the delay doubles from the first one).
	DefaultPauseRetryMax = 5 * time.Minute
	// DefaultPauseRetryWindow is the time, from the first transient pause that the loop saw, after which it stops.
	DefaultPauseRetryWindow = 30 * time.Minute
	// DefaultPauseRetryMaxTries is the number of repetitions after which it stops.
	DefaultPauseRetryMaxTries = 12
)

// PausedTask is a paused task of the failover class as the loop sees it.
type PausedTask struct {
	ID     int64
	Kind   string
	Server string
	// Detail is the reason that the task recorded when it paused.
	Detail string
	// PausedAt is when the task paused (its last update). With Detail it names the pause: a repetition acts only on the pause that was read.
	PausedAt time.Time
}

// PauseRetryPorts is what the loop reads and does.
type PauseRetryPorts interface {
	// Paused lists the paused tasks of the failover class. ErrAutoNotLeader when this server is not the manager leader (the loop then does nothing).
	Paused(ctx context.Context) ([]PausedTask, error)
	// Resume makes the task pending and runs it, as the repeated request does but with the options that the run already has, only while the task is
	// still in the pause that t describes (its time and its detail). task.ErrNotPaused when it is not (an operator resumed it, and it may have paused
	// again for another cause). ErrAutoNotLeader when this server is not the leader any more.
	Resume(ctx context.Context, t PausedTask) error
	// Audit records one repetition, or the end of the repetitions.
	Audit(ctx context.Context, t PausedTask, details map[string]any)
	// GiveUp says, in the detail of the pause that t describes and in the alert failoverBlocked of its server (raised when none is open), that the
	// automatic repetitions ended.
	GiveUp(ctx context.Context, t PausedTask, message string)
	// Settled ends the alert that GiveUp raised itself, when the task is no longer paused.
	Settled(ctx context.Context, t PausedTask)
	// Log is for the reasons.
	Log(msg string, kv ...any)
}

// PauseRetry is the loop on the manager leader.
type PauseRetry struct {
	P        PauseRetryPorts
	Interval time.Duration // default 10 s
	First    time.Duration // default DefaultPauseRetryFirst
	Max      time.Duration // default DefaultPauseRetryMax
	Window   time.Duration // default DefaultPauseRetryWindow
	MaxTries int           // default DefaultPauseRetryMaxTries
	Sleep    func(ctx context.Context, d time.Duration) error
	Now      func() time.Time

	mu    sync.Mutex
	tasks map[int64]*retryState
}

// retryState is what the loop remembers of one task. It lives in memory: a new leader starts the window again, which is safe because a repetition of such a
// pause cannot do harm (the bound exists so that a cause that does not go away is shown to the operator, not to protect the cluster).
type retryState struct {
	firstSeen time.Time
	tries     int
	next      time.Time
	gaveUp    bool
	settled   bool
	// last is the pause as it was last seen, for the end of the alert that the give-up raised.
	last PausedTask
	// seen is the last look at which the task was paused for a transient cause.
	seen time.Time
}

func (a *PauseRetry) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// delay is the wait before repetition number n (1 is the first): First, doubled each time, up to Max.
func (a *PauseRetry) delay(n int) time.Duration {
	d := orDur(a.First, DefaultPauseRetryFirst)
	m := orDur(a.Max, DefaultPauseRetryMax)
	for i := 1; i < n && d < m; i++ {
		d *= 2
	}
	if d > m {
		d = m
	}
	return d
}

// Step is one look at the paused tasks and, for each one that is due, one repetition. It returns the ids that it resumed, for the tests. A repetition is
// counted and audited only when the resume was accepted.
func (a *PauseRetry) Step(ctx context.Context) ([]int64, error) {
	list, err := a.P.Paused(ctx)
	if err != nil {
		if errors.Is(err, ErrAutoNotLeader) {
			a.mu.Lock()
			a.tasks = nil // a server that is not the leader keeps no count: the next leader counts for itself
			a.mu.Unlock()
			return nil, nil
		}
		return nil, err
	}
	now := a.now()
	window := orDur(a.Window, DefaultPauseRetryWindow)
	maxTries := a.MaxTries
	if maxTries <= 0 {
		maxTries = DefaultPauseRetryMaxTries
	}
	a.mu.Lock()
	if a.tasks == nil {
		a.tasks = map[int64]*retryState{}
	}
	live := map[int64]bool{}
	var due, ended []PausedTask
	var endedWhy []string
	for _, t := range list {
		// Every paused task is listed as live: a task whose detail was rewritten at the give-up is still paused, and its alert must stay.
		live[t.ID] = true
		if !task.IsTransientPause(t.Detail) {
			continue
		}
		st := a.tasks[t.ID]
		if st == nil {
			st = &retryState{firstSeen: now, next: now.Add(a.delay(1))}
			a.tasks[t.ID] = st
		}
		st.seen, st.last = now, t
		if st.gaveUp || now.Before(st.next) {
			continue
		}
		if st.tries >= maxTries || now.Sub(st.firstSeen) >= window {
			st.gaveUp = true
			ended = append(ended, t)
			endedWhy = append(endedWhy, fmt.Sprintf("%d repetitions in %s", st.tries, now.Sub(st.firstSeen).Round(time.Second)))
			continue
		}
		// The next look at this task is after the delay of the next repetition, whether this one is accepted or not, so that a refusal does not make the loop
		// ask at every look; a refusal is not counted.
		st.next = now.Add(a.delay(st.tries + 1))
		due = append(due, t)
	}
	var settled []PausedTask
	for id, st := range a.tasks {
		if live[id] {
			continue
		}
		if st.gaveUp && !st.settled {
			st.settled = true
			settled = append(settled, st.last)
		}
		if now.Sub(st.seen) > window {
			// The task has not been paused for a transient cause for a whole window: it ended, or it moved on. A task that is running again after a
			// repetition keeps its count meanwhile, so that its pauses share one bound.
			delete(a.tasks, id)
		}
	}
	a.mu.Unlock()

	for _, t := range settled {
		a.P.Settled(ctx, t)
	}
	for i, t := range ended {
		msg := fmt.Sprintf("The automatic repetitions ended after %s.", endedWhy[i])
		a.P.GiveUp(ctx, t, msg)
		a.P.Audit(ctx, t, map[string]any{"task": t.ID, "server": t.Server, "retry": "ended", "detail": endedWhy[i]})
		a.P.Log("failover paused task: automatic repetitions ended", "task", t.ID, "server", t.Server)
	}
	var resumed []int64
	for _, t := range due {
		if err := a.P.Resume(ctx, t); err != nil {
			if errors.Is(err, ErrAutoNotLeader) {
				break
			}
			if !errors.Is(err, task.ErrNotPaused) { // an operator that was first needs no word
				a.P.Log("failover paused task: the repetition failed", "task", t.ID, "error", err.Error())
			}
			continue
		}
		a.mu.Lock()
		st := a.tasks[t.ID]
		st.tries++
		n := st.tries
		st.next = a.now().Add(a.delay(n + 1))
		a.mu.Unlock()
		a.P.Audit(ctx, t, map[string]any{"task": t.ID, "server": t.Server, "retry": n, "of": maxTries, "reason": t.Detail})
		a.P.Log("failover paused task: repeated the step", "task", t.ID, "server", t.Server, "try", n, "of", maxTries)
		resumed = append(resumed, t.ID)
	}
	return resumed, nil
}

// Run loops until ctx ends.
func (a *PauseRetry) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if _, err := a.Step(ctx); err != nil && ctx.Err() == nil {
			a.P.Log("failover paused task: the tasks cannot be read", "error", err.Error())
		}
		d := orDur(a.Interval, 10*time.Second)
		if a.Sleep != nil {
			if a.Sleep(ctx, d) != nil {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(d):
		}
	}
}
