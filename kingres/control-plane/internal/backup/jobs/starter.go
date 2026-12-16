// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The long tasks of this feature never run inside the poll loop of the task engine (design 11.1): the poll loop runs one task at a time and a backup that held it would
// stop every other task. A task is started by Starter, which claims it and runs it in a goroutine of its own with a mark in the context; a run that has no mark was
// claimed by the poll (after a change of the leader, or while the engine was not yet ready), and its first step pauses it. Resumer then resumes it the right way.
type heldKey struct{}

// Held reports whether the context belongs to a run that Starter or Resumer made.
func Held(ctx context.Context) bool { v, _ := ctx.Value(heldKey{}).(bool); return v }

// WithHeld marks a context as that of a run in a goroutine of its own.
func WithHeld(ctx context.Context) context.Context { return context.WithValue(ctx, heldKey{}, true) }

// TakenOver is the reason a task gives when the poll loop claimed it; Resumer looks for it.
const TakenOver = "The task was claimed by the poll loop of the task engine and is resumed by the starter of the backup feature."

// takenOverLegacy is the start of the reason that earlier versions wrote (a machine code in front of the sentence); a task paused by one of them is still resumed.
const takenOverLegacy = "taken_over"

// checkHeld is the first thing a long step does.
func checkHeld(ctx context.Context) error {
	if Held(ctx) {
		return nil
	}
	return task.Pause(TakenOver)
}

// Starter starts the tasks of the feature.
type Starter struct {
	// Engine returns the task engine, nil while it is not running yet.
	Engine func() *task.Engine
	// BG is the context the runs live under (default: background).
	BG  func() context.Context
	Log *slog.Logger

	wg sync.WaitGroup
}

// ErrEngineNotRunning is returned while the task engine has not started.
var ErrEngineNotRunning = errors.New("the task engine is not running yet")

func (s *Starter) bg() context.Context {
	if s.BG != nil {
		return s.BG()
	}
	return context.Background()
}

func (s *Starter) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Start creates the task and claims it in one step, so that the poll loop cannot take it, and runs it in a goroutine. The error is that of Submit
// (task.ErrSubjectBusy, *task.ExcludedError).
func (s *Starter) Start(ctx context.Context, kind, subjType, subjID string, input any, actor string) (task.Task, error) {
	eng := s.Engine()
	if eng == nil {
		return task.Task{}, ErrEngineNotRunning
	}
	if err := s.checkConflicts(ctx, eng, kind); err != nil {
		return task.Task{}, err
	}
	t, run, err := eng.SubmitHeld(ctx, kind, task.Subject{Type: subjType, ID: subjID}, input, actor)
	if err != nil {
		return task.Task{}, err
	}
	s.wg.Add(1)
	go func() { //nolint:contextcheck // the run outlives the request
		defer s.wg.Done()
		if err := run(WithHeld(s.bg()), nil); err != nil && s.bg().Err() == nil {
			s.log().Error("a backup task ended with an error", "task", t.ID, "kind", kind, "error", err)
		}
	}()
	return t, nil
}

// Resume resumes a paused task and runs it in a goroutine of its own, as a run that this starter began (the task engine's Resume refuses a task that is not paused).
func (s *Starter) Resume(ctx context.Context, id int64) error {
	eng := s.Engine()
	if eng == nil {
		return ErrEngineNotRunning
	}
	if err := eng.Resume(ctx, id); err != nil {
		return err
	}
	s.wg.Add(1)
	go func() { //nolint:contextcheck // the run outlives the request
		defer s.wg.Done()
		if err := eng.RunNow(WithHeld(s.bg()), id, nil); err != nil && s.bg().Err() == nil {
			s.log().Error("a resumed backup task ended with an error", "task", id, "error", err)
		}
	}()
	return nil
}

// TaskOf reads a task (the operations that end a restore look at the state of its task).
func (s *Starter) TaskOf(ctx context.Context, id int64) (task.Task, error) {
	eng := s.Engine()
	if eng == nil {
		return task.Task{}, ErrEngineNotRunning
	}
	return eng.Get(ctx, id)
}

// CancelPaused ends a task that is paused, and only while it is paused: a task that was resumed meanwhile is not touched (a cancel of a running task is a request, and
// this one is not asked for). It is an error when the task is not ended afterwards.
func (s *Starter) CancelPaused(ctx context.Context, id int64) error {
	eng := s.Engine()
	if eng == nil {
		return ErrEngineNotRunning
	}
	t, err := eng.Get(ctx, id)
	if err != nil {
		return err
	}
	if t.State != task.Paused {
		return fmt.Errorf("the task is %s, not paused", t.State)
	}
	if err := eng.Cancel(ctx, id); err != nil {
		return err
	}
	if t, err = eng.Get(ctx, id); err != nil {
		return err
	}
	if t.State.Active() {
		return fmt.Errorf("the task is %s: it was resumed while it was ended", t.State)
	}
	return nil
}

// Wait waits for the runs that were started (for the end of the process and for tests).
func (s *Starter) Wait() { s.wg.Wait() }

// Resumer resumes the tasks of the feature that the poll loop took over, on the leader only.
type Resumer struct {
	Starter  *Starter
	IsLeader func(ctx context.Context) bool
	Every    time.Duration
}

// Once resumes every paused task of the feature whose reason is TakenOver and returns how many it resumed.
func (r *Resumer) Once(ctx context.Context) (int, error) {
	if r.IsLeader != nil && !r.IsLeader(ctx) {
		return 0, nil
	}
	eng := r.Starter.Engine()
	if eng == nil {
		return 0, nil
	}
	tasks, err := eng.List(ctx, 200)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range tasks {
		if t.State != task.Paused || !strings.HasPrefix(t.Kind, "backup.") || (!strings.HasPrefix(t.Detail, TakenOver) && !strings.HasPrefix(t.Detail, takenOverLegacy)) {
			continue
		}
		if err := eng.Resume(ctx, t.ID); err != nil {
			continue // someone else resumed it, or it ended
		}
		n++
		id := t.ID
		r.Starter.wg.Add(1)
		go func() { //nolint:contextcheck // the run outlives the pass
			defer r.Starter.wg.Done()
			if err := eng.RunNow(WithHeld(r.Starter.bg()), id, nil); err != nil && r.Starter.bg().Err() == nil {
				r.Starter.log().Error("a resumed backup task ended with an error", "task", id, "error", err)
			}
		}()
	}
	return n, nil
}

// Run calls Once every Every (default a minute) until ctx ends.
func (r *Resumer) Run(ctx context.Context) {
	every := r.Every
	if every <= 0 {
		every = time.Minute
	}
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			if _, err := r.Once(ctx); err != nil {
				r.Starter.log().Warn("looking for backup tasks to resume failed", "error", err)
			}
		}
	}
}

// readers are the kinds that read a lineage for long while they run: an expiry that deletes beside them could take away what they read (design 11.3).
var readers = map[string]bool{KindRun: true, KindVerify: true, "backup.restore.table": true, "backup.restore.database": true, "backup.restore.cluster": true, "backup.restore.instance": true}

// Conflict says whether a task of kind may not start beside an unfinished task of kind other: an expiry never runs beside a backup, a verification or a restore.
func Conflict(kind, other string) bool {
	return kind == KindExpire && readers[other] || readers[kind] && other == KindExpire
}

// checkConflicts refuses the start of a task that Conflict names an unfinished task for. The check and the start are not one step: a conflicting task that starts
// between them is not seen, which the exclusion rows of the system database do not cover either (they are about server operations); the retention itself re-reads the
// repository before it deletes (design 11.3).
func (s *Starter) checkConflicts(ctx context.Context, eng *task.Engine, kind string) error {
	tasks, err := eng.List(ctx, 500)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t.State.Active() && Conflict(kind, t.Kind) {
			return &task.ExcludedError{Kind: kind, Other: t.Kind}
		}
	}
	return nil
}
