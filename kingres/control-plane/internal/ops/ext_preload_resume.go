// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// ResumeTask is resumeTask (contract 0.37.0; 0.41.0 adds wal.move): a paused preload.update task goes on from the step where it paused. The preload task pauses
// for a failover or an instance task that is unfinished, for a standby copy that outlasts the wait of the read back, and for an instance that an operator stopped
// or whose server is being stopped; every step of it is idempotent, so it simply runs again. Other kinds are not resumable by this call (a rebalance or a drain
// has its own request; a database import goes on when its request is repeated).
func (o *Ops) ResumeTask(ctx context.Context, id int64) (task.Task, error) {
	eng := o.Engine()
	if eng == nil {
		return task.Task{}, problem.New(problem.NotFound, "No such task.")
	}
	t, err := eng.Get(ctx, id)
	if err != nil {
		return task.Task{}, err
	}
	if t.Kind == KindWalMove {
		return o.resumeWalMove(ctx, t)
	}
	if t.Kind != KindPreloadUpdate {
		return task.Task{}, problem.New(problem.UnsupportedOp, resumeRefusal(t.Kind))
	}
	if t.State != task.Paused {
		return task.Task{}, problem.New(problem.OperationInProgress, "The task is not paused.")
	}
	if err := eng.Resume(ctx, id); err != nil {
		if errors.Is(err, task.ErrNotPaused) {
			return task.Task{}, problem.New(problem.OperationInProgress, "The task is not paused.")
		}
		return task.Task{}, err
	}
	o.wg.Add(1)
	go func() { //nolint:contextcheck // the run outlives the request
		defer o.wg.Done()
		if err := eng.RunNow(o.bg(), id, nil); err != nil && o.bg().Err() == nil { //nolint:contextcheck // the background run outlives the request
			o.Log.Error("task ended with an error", "task", id, "kind", KindPreloadUpdate, "error", err)
		}
	}()
	return eng.Get(ctx, id)
}

// resumeRefusal is the text of the 422 that resumeTask answers for a kind it does not resume. A server.add is not resumed because its failure is cleaned up by the task
// itself (design D4: the other servers stop trusting the new one, it discards what it created, its certificate is revoked), so there is nothing to go on from: the same
// request made again (addServer) starts a new task and rolls forward what a failure after the registration began left.
func resumeRefusal(kind string) string {
	switch kind {
	case "server.add":
		return "A server.add is not resumed: a failed one is cleaned up by the task itself (or, once the server is being registered, kept so that the next attempt finishes it). Make the request again (addServer, POST /servers); its steps are repeatable and it rolls forward."
	}
	return "Only a paused change of the preload list or a paused move of the WAL can be resumed with this request."
}
