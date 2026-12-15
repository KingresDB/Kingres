// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Start, stop and restart of one local instance that is not the one that hosts the system database (a standby, a second primary): the operation acts on that
// directory alone and changes nothing in the state of the system database (o.life), which belongs to the first instance. The first instance keeps the older
// behaviour of start, stop and restart (instancerun.go, instancectl.go).

// LocalTarget says which local directory a catalog instance is and whether the operation acts on it alone.
type LocalTarget struct {
	// Dir is the directory id of the instance on this server.
	Dir int
	// Alone is true when the instance does not host the system database, so that its stop, start and restart touch nothing else.
	Alone bool
}

// LocalTargetOfPort resolves the instance that listens on port to its directory. ok is false when this server has no such instance (or none that is finished).
func (o *Ops) LocalTargetOfPort(port int) (LocalTarget, bool) {
	if o.LocalDirOfPort == nil || port <= 0 {
		return LocalTarget{}, false
	}
	dir, hostsSystemDB, ok := o.LocalDirOfPort(port)
	if !ok {
		return LocalTarget{}, false
	}
	return LocalTarget{Dir: dir, Alone: !hostsSystemDB}, true
}

// lifecycleOne is the control of one instance, without the fan-out to every primary that lifecycleCtl does.
func (o *Ops) lifecycleOne() (LifecycleControl, error) {
	l, ok := o.Instances.(LifecycleControl)
	if !ok || l == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server is not configured to manage a PostgreSQL instance (pg-bin-dir).")
	}
	return l, nil
}

// InstanceRunning says whether the instance in directory dir runs.
func (o *Ops) InstanceRunning(ctx context.Context, dir int) (bool, error) {
	lc, err := o.lifecycleOne()
	if err != nil {
		return false, err
	}
	return lc.Running(ctx, dir)
}

// OtherOp is what StopOne, StartOne and RestartOne do.
type OtherOp string

// The operations on one local instance.
const (
	OtherStop    OtherOp = "stop"
	OtherStart   OtherOp = "start"
	OtherRestart OtherOp = "restart"
)

// RunOne checks the state of the instance in directory dir against the operation (the same conflicts as the first instance), records the task of catalog instance id
// and runs the operation in the background. The caller has checked force and no_replica_available.
func (o *Ops) RunOne(ctx context.Context, op OtherOp, id string, dir int, actor string) (task.Task, error) {
	lc, err := o.lifecycleOne()
	if err != nil {
		return task.Task{}, err
	}
	up, err := lc.Running(ctx, dir)
	if err != nil {
		return task.Task{}, problem.New(problem.ServiceUnavailable, "The state of the instance cannot be read.").WithRetryAfter(5)
	}
	var kind, step string
	switch op {
	case OtherStop:
		if !up {
			return task.Task{}, problem.New(problem.InstanceAlreadyStopped, "The instance is already stopped (or being stopped).")
		}
		kind, step = KindInstanceStop, stopStep
	case OtherStart:
		if up {
			return task.Task{}, problem.New(problem.InstanceAlreadyRunning, "The instance is already running (or being started).")
		}
		kind, step = KindInstanceStart, startStep
	default:
		if !up {
			return task.Task{}, problem.New(problem.InstanceAlreadyStopped, "The instance is stopped; use startThisServerInstance.")
		}
		kind, step = KindInstanceRestart, restartStep
	}
	rec := o.recorder()
	wctx, cancel := context.WithTimeout(ctx, settleTimeout)
	t, err := rec.Record(wctx, newInstanceTask(kind, step, id, actor))
	cancel()
	if err != nil {
		return task.Task{}, o.recordProblem(err)
	}
	o.wg.Add(1)
	go func() { //nolint:contextcheck // the run outlives the request
		defer o.wg.Done()
		o.runOne(lc, rec, op, dir, t)
	}()
	return t, nil
}

func (o *Ops) runOne(lc LifecycleControl, rec TaskRecorder, op OtherOp, dir int, t task.Task) {
	timeout := startTimeout
	if op != OtherStart {
		timeout += stopTimeout
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(o.bg()), timeout)
	defer cancel()
	var err error
	h, _ := o.Instances.(interface{ HoldStopped(id int, on bool) })
	switch op {
	case OtherStop:
		if h != nil {
			h.HoldStopped(dir, true) // the supervision of the standbys must not start it again
		}
		err = lc.Stop(ctx, dir)
		if err != nil && h != nil {
			h.HoldStopped(dir, false)
		}
		if err == nil {
			if up, rerr := lc.Running(ctx, dir); rerr == nil && up {
				err = problem.New(problem.ServiceUnavailable, "the instance is still running after the shutdown")
				if h != nil {
					h.HoldStopped(dir, false) // it was not stopped, so there is nothing to keep stopped
				}
			}
		}
	case OtherStart:
		if h != nil {
			h.HoldStopped(dir, false)
		}
		err = lc.Start(ctx, dir)
	default:
		err = lc.Restart(ctx, dir)
	}
	if err != nil {
		o.Log.Error("the operation on one instance failed", "task", t.ID, "operation", string(op), "directory", dir, "error", err)
	}
	fin := ended(t, err)
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer scancel()
	if serr := rec.Settle(sctx, fin); serr != nil {
		o.Log.Error("writing the end of the task of an instance operation", "task", t.ID, "error", serr)
		o.keep(fin)
	}
}

// recordProblem turns a refusal of the task record into the problem the first instance answers.
func (o *Ops) recordProblem(err error) error {
	if isSubjectBusy(err) {
		return problem.New(problem.OperationInProgress, "Another operation on this instance is still running.")
	}
	if isExcluded(err) {
		return problem.New(problem.FailoverInProgress, "A failover of this instance's shard group is in progress; try again when it has finished.")
	}
	return problem.New(problem.ServiceUnavailable, "The operation cannot be recorded now; try again when the leader can be reached.").WithRetryAfter(5)
}

func isSubjectBusy(err error) bool { return errors.Is(err, task.ErrSubjectBusy) }

func isExcluded(err error) bool { return errors.As(err, new(*task.ExcludedError)) }
