// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The task memory.run (phase 20, design section 9): one manual run of the warm-up. It is created and claimed by SubmitHeld and run in a goroutine of
// its own, never through the poll loop of the engine (which runs one claimed task to its end before it claims the next); the run's rows are written
// by the steps. A run that the poll loop claims anyway (after a change of the leader, or the race of a resume) pauses itself at once and waits for a click
// (M13); the click resumes the task and runs it in a goroutine again, and resumes it up to three times more when the loop takes it again (M16).

// KindWarmupRun is the task kind; its subject is warmup/run.
const KindWarmupRun = "memory.run"

type warmupRunInput struct {
	RunID int64  `json:"runId"`
	Actor string `json:"actor"`
}

const (
	stepRunPlan   = "Plan the run"
	stepRunWarm   = "Warm"
	stepRunRecord = "Record the run"
)

// The marker of a goroutine of the phase: the context that the held start and the resume give to the run of the task carries it (it reaches Step.Run,
// design test T-E1), and the context of a task that the poll loop claimed does not.
type detachedKey struct{}

func withDetached(ctx context.Context) context.Context {
	return context.WithValue(ctx, detachedKey{}, true)
}

func isDetached(ctx context.Context) bool {
	v, _ := ctx.Value(detachedKey{}).(bool)
	return v
}

// warmupResumeCheck is how long after a resume the click looks whether the poll loop took the task again; warmupResumeTries is how often it resumes
// again before it leaves the run paused (M16).
var (
	warmupResumeCheck = 10 * time.Second
	warmupResumeTries = 3
)

// Supervisor is the supervisor of the leader: the give-way function over the system database and the replication topology, and the calls to the servers.
// WarmSupervisor is the supervisor of the leader (the keeper and the runs work through the same one).
func (o *Ops) WarmSupervisor() *warmup.Supervisor { return o.warmSupervisor() }

func (o *Ops) warmSupervisor() *warmup.Supervisor {
	return &warmup.Supervisor{Gate: &warmup.GiveWayer{Core: o.Warmup(), Topology: o.WarmTopology}, Slicer: warmSlicer{o: o}}
}

// warmSlicer is the Slicer of the leader; without one every call is an error (the supervisor waits and gives up after limits.maxWaitMinutes).
type warmSlicer struct{ o *Ops }

func (w warmSlicer) Slice(ctx context.Context, server string, req wire.WarmSliceRequest) (wire.WarmSliceResponse, error) {
	if w.o.WarmSlicer == nil {
		return wire.WarmSliceResponse{}, errors.New("this server cannot warm tables")
	}
	return w.o.WarmSlicer.Slice(ctx, server, req)
}

func (w warmSlicer) Stop(ctx context.Context, server string, req wire.WarmStopRequest) error {
	if w.o.WarmSlicer == nil {
		return errors.New("this server cannot warm tables")
	}
	return w.o.WarmSlicer.Stop(ctx, server, req)
}

// PrepareWarmupRun reads the switch (the part manual: no run is created while it is off, rule 1), plans the run on every instance (the refusals of the
// start are answered here), and stores it as pending. It returns the id of the run and the input of the task.
func (o *Ops) PrepareWarmupRun(ctx context.Context, actor string, req warmup.RunRequest) (int64, any, error) {
	core := o.Warmup()
	s, err := core.Reader.Require(ctx, warmup.PartManual)
	if err != nil {
		return 0, nil, err
	}
	plan, err := core.PlanRun(ctx, o.WarmupInspector(), req, s)
	if err != nil {
		return 0, nil, err
	}
	id, err := core.CreateRun(ctx, actor, plan)
	if err != nil {
		return 0, nil, err
	}
	return id, warmupRunInput{RunID: id, Actor: actor}, nil
}

// StartWarmupRun starts a run: the plan and the rows, then the task, held and run in a goroutine of its own.
func (o *Ops) StartWarmupRun(ctx context.Context, actor string, req warmup.RunRequest) (task.Task, error) {
	id, in, err := o.PrepareWarmupRun(ctx, actor, req)
	if err != nil {
		return task.Task{}, err
	}
	t, err := o.StartTaskHeld(ctx, KindWarmupRun, "warmup", "run", in, actor)
	if err != nil {
		_ = o.Warmup().DeleteRun(context.WithoutCancel(ctx), id)
		if errors.Is(err, task.ErrSubjectBusy) {
			return t, problem.New(problem.WarmupRunInProgress, "A run is still in progress; wait for it, or cancel it.")
		}
		return t, err
	}
	if err := o.Warmup().AttachRunTask(context.WithoutCancel(ctx), id, t.ID); err != nil && o.Log != nil {
		o.Log.Warn("warm-up: the task of the run could not be recorded", "run", id, "task", t.ID, "error", err)
	}
	return t, nil
}

func (o *Ops) warmRunDefinitions() []task.Definition {
	return []task.Definition{{
		Kind: KindWarmupRun,
		Steps: []task.Step{
			{Name: stepRunPlan, Run: o.stepRunPlan},
			{Name: stepRunWarm, Interruptible: true, Run: o.stepRunWarm},
			{Name: stepRunRecord, Run: o.stepRunRecord},
		},
		// A run is a reading: it can be ended at any time and leaves nothing to undo, so every cancel is accepted and the step is interruptible.
		Cancellable: func(task.Task) bool { return true },
		OnFail:      o.runOnFail,
	}}
}

func (o *Ops) stepRunPlan(ctx context.Context, env *task.Env) error {
	in, err := inputOf[warmupRunInput](env.Task)
	if err != nil {
		return err
	}
	info, err := o.Warmup().RunInfo(ctx, in.RunID)
	if err != nil {
		return err
	}
	if !info.Active() {
		return fmt.Errorf("the run %d is already %s", in.RunID, info.State)
	}
	if info.State == "pending" {
		return o.Warmup().SetRunState(ctx, in.RunID, "running", "")
	}
	return nil
}

// stepRunWarm works every server of the run at the same time (warmup.ExecuteRun).
func (o *Ops) stepRunWarm(ctx context.Context, env *task.Env) error {
	in, err := inputOf[warmupRunInput](env.Task)
	if err != nil {
		return err
	}
	core := o.Warmup()
	if !isDetached(ctx) {
		// The poll loop of the engine claimed the task: it runs one claimed task to its end, so a run of hours must not run here. The step does the short
		// thing: the run is paused with the reason, its running items are interrupted, and the task pauses itself until an operator resumes it.
		if err := core.MarkClaimedByLoop(ctx, in.RunID); err != nil {
			return err
		}
		return task.Pause("taken over by the task engine's poll loop; resume to continue")
	}
	o.preemptKeeper(ctx, in.RunID)
	res, err := core.ExecuteRun(ctx, o.warmSupervisor(), in.RunID)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err() // a cancel, a lost lease or a shutdown: the engine knows which
	}
	if res.CancelReason != "" {
		// A switch is off: the run ends canceled, with the reason as its detail. The cancel of the task ends the step by its context.
		_ = core.SetRunCode(ctx, in.RunID, "switched_off")
		eng := o.Engine()
		if eng == nil {
			return errors.New("the task engine is not running")
		}
		if err := eng.Cancel(context.WithoutCancel(ctx), env.Task.ID); err != nil && !errors.Is(err, task.ErrNotCancellable) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(15 * time.Second):
			return errors.New("the cancel of the run did not end the step")
		}
	}
	return nil
}

func (o *Ops) stepRunRecord(ctx context.Context, env *task.Env) error {
	in, err := inputOf[warmupRunInput](env.Task)
	if err != nil {
		return err
	}
	core := o.Warmup()
	if _, err := core.FinishFromItems(ctx, in.RunID); err != nil {
		return err
	}
	// The retention of the runs: a finished run older than runRetentionDays goes, with its items.
	if s, err := core.Reader.Read(ctx); err == nil && s.RunRetentionDays > 0 {
		if _, err := core.PruneRuns(ctx, s.RunRetentionDays); err != nil && o.Log != nil {
			o.Log.Warn("warm-up: removing the old runs failed", "error", err)
		}
	}
	return nil
}

// runOnFail runs after a task that was canceled or failed: the items that did not finish are canceled and the run takes its end state. Warming has
// nothing to undo.
func (o *Ops) runOnFail(ctx context.Context, t task.Task) {
	in, err := inputOf[warmupRunInput](t)
	if err != nil {
		return
	}
	core := o.Warmup()
	state, code := "failed", "failed"
	if t.Error != nil {
		if t.Error.Code == task.CodeCanceled {
			state, code = "canceled", ""
		} else if t.Error.Code != "" {
			code = t.Error.Code
		}
	}
	if err := core.CancelItems(ctx, in.RunID); err != nil && o.Log != nil {
		o.Log.Warn("warm-up: the items of an ended run could not be closed", "run", in.RunID, "error", err)
	}
	if err := core.SetRunState(ctx, in.RunID, state, code); err != nil && o.Log != nil {
		o.Log.Warn("warm-up: the end of a run could not be recorded", "run", in.RunID, "error", err)
	}
}

// PauseWarmupRun pauses a run: every instance waits at its next slice (409 warmup_run_finished for a run that has finished).
func (o *Ops) PauseWarmupRun(ctx context.Context, id int64) (warmup.Run, error) {
	core := o.Warmup()
	if err := core.PauseRun(ctx, id); err != nil {
		return warmup.Run{}, err
	}
	if h := o.OnWarmupRunChange; h != nil {
		h(ctx)
	}
	return core.GetRun(ctx, id)
}

// ResumeWarmupRun ends the pause. A run whose task paused itself after the poll loop claimed it is resumed through the engine and run in a goroutine of
// the phase; when the loop takes it again meanwhile, the resume is repeated (design section 9, point 3, M16).
func (o *Ops) ResumeWarmupRun(ctx context.Context, id int64) (warmup.Run, error) {
	core := o.Warmup()
	was, err := core.ClearRunPause(ctx, id)
	if err != nil {
		return warmup.Run{}, err
	}
	o.preemptKeeper(ctx, id)
	if was.PauseReason != nil && *was.PauseReason == warmup.PauseClaimedByLoop && was.TaskID != nil {
		if err := o.resumeLoopTask(ctx, id, *was.TaskID, 0); err != nil {
			return warmup.Run{}, err
		}
	}
	return core.GetRun(ctx, id)
}

// resumeLoopTask resumes the task of a run and runs it in a goroutine of the phase; ten seconds later it looks whether the poll loop took it again.
func (o *Ops) resumeLoopTask(ctx context.Context, runID, taskID int64, attempt int) error {
	eng := o.Engine()
	if eng == nil {
		return problem.New(problem.ServiceUnavailable, "The task engine is not running yet.").WithRetryAfter(5)
	}
	if err := eng.Resume(ctx, taskID); err != nil {
		if errors.Is(err, task.ErrNotPaused) {
			return nil // somebody ran it already
		}
		return err
	}
	o.Go(func() {
		if err := eng.RunNow(withDetached(o.bg()), taskID, nil); err != nil && o.bg().Err() == nil && o.Log != nil {
			o.Log.Warn("warm-up: a resumed run ended with an error", "run", runID, "task", taskID, "error", err)
		}
	})
	if attempt < warmupResumeTries {
		o.Go(func() { o.checkResumed(runID, taskID, attempt) })
	}
	return nil
}

// checkResumed resumes a run again when the poll loop took its task after the resume (the engine has no held resume, so the window is real but rare).
func (o *Ops) checkResumed(runID, taskID int64, attempt int) {
	select {
	case <-o.bg().Done():
		return
	case <-time.After(warmupResumeCheck):
	}
	ctx := o.bg()
	info, err := o.Warmup().RunInfo(ctx, runID)
	if err != nil || !info.Active() || info.PauseReason == nil || *info.PauseReason != warmup.PauseClaimedByLoop {
		return
	}
	if _, err := o.Warmup().ClearRunPause(ctx, runID); err != nil {
		return
	}
	if err := o.resumeLoopTask(ctx, runID, taskID, attempt+1); err != nil && o.Log != nil {
		o.Log.Warn("warm-up: the resume of a run was repeated and failed", "run", runID, "error", err)
	}
}

// ExpireWarmupRuns ends the runs that have been paused for longer than limits.maxPauseMinutes: they end canceled with the code paused_too_long.
func (o *Ops) ExpireWarmupRuns(ctx context.Context) error {
	core := o.Warmup()
	s, err := core.Reader.Read(ctx)
	if err != nil {
		return err
	}
	late, err := core.PausedTooLong(ctx, time.Duration(s.Limits.MaxPauseMinutes)*time.Minute)
	if err != nil {
		return err
	}
	eng := o.Engine()
	for _, r := range late {
		_ = core.SetRunCode(ctx, r.ID, "paused_too_long")
		if r.TaskID != nil && eng != nil {
			if err := eng.Cancel(ctx, *r.TaskID); err == nil {
				continue
			}
		}
		// No task to cancel (or it could not be): the run itself ends.
		_ = core.CancelItems(ctx, r.ID)
		_ = core.SetRunState(ctx, r.ID, "canceled", "paused_too_long")
	}
	return nil
}

// HasPausedWarmupRun is the gate of the job that ends a pause that lasted too long: the job runs only while a run is paused.
func (o *Ops) HasPausedWarmupRun(ctx context.Context) (bool, error) {
	ov, err := o.Warmup().Overview(ctx)
	if err != nil {
		return false, err
	}
	return len(ov.PausedRuns) > 0, nil
}

// WarmupStopAll tells every server to end the slices that run (pauseAllWarming and a switch that goes off): they stop before their next chunk, and the
// give-way function keeps the leader from sending the next one. A server that cannot be reached is logged; its slice ends by its own deadline.
func (o *Ops) WarmupStopAll(ctx context.Context) {
	if o.WarmSlicer == nil {
		return
	}
	var wg sync.WaitGroup
	for _, s := range o.preloadServers(ctx) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := o.WarmSlicer.Stop(c, s, wire.WarmStopRequest{All: true}); err != nil && o.Log != nil {
				o.Log.Warn("warm-up: the stop could not be sent", "server", s, "error", err)
			}
		}()
	}
	wg.Wait()
}

// preemptKeeper tells the keeper that a run works on its instances (O6): the passes of the keeper on them end at their next slice and keep their
// cursors; the give-way function keeps the keeper away for as long as the run works there.
func (o *Ops) preemptKeeper(ctx context.Context, runID int64) {
	h := o.WarmKeeperPreempt
	if h == nil {
		return
	}
	items, err := o.Warmup().LoadItems(ctx, runID)
	if err != nil {
		return
	}
	keys := make([]warmup.Key, 0, len(items))
	for _, it := range items {
		keys = append(keys, warmup.Key{ServerID: it.ServerID, InstanceID: it.InstanceID})
	}
	h(ctx, keys)
}
