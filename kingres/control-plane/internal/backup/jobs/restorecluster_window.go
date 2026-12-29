// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// restoreWindowCover is how long the run trusts its lease while the system database is stopped (ExtendLease): the restore of the chains of every group is a copy of the data,
// and its time is not known. A restore that takes longer stops by itself (the lease guard) and is continued from the journal by ContinueWindow when kingresd is started again.
const restoreWindowCover = 6 * time.Hour

// The names the window gives its parts in the journal (the others are the names of the steps of the instance restore).
const (
	stepCommitted  = "committed"
	stepStopped    = "stop"
	stepReplayed   = "start"
	stepPromoted   = "promote"
	stepReconciled = "reconciled"
)

// rcWindow is the part of a cluster restore in which the system database does not answer: from the stop of every instance (the map group is one of them) to the promotion of
// the map group and the writing of the restore's own task into the restored system database. The task engine records each step of a task in that database, so it could not
// record the steps of this part one by one (the task ended with "connection refused" after the stop). It is therefore one engine step, with its lease extended as for the stop
// of the map group in a failover; what has been done is in the journal on the disk, so that the step is repeatable, and a kingresd that is started again in the middle of it
// goes on from the journal (ContinueWindow). Design 13.2, the note of 2026-12-06.
func (t *Tasks) rcWindow(ctx context.Context, env *task.Env) error {
	r, err := t.rcLoad(ctx, env)
	if err != nil {
		return err
	}
	return r.window(ctx)
}

func (r *rcRun) window(ctx context.Context) error {
	if !r.j.Done(stepStopped) {
		if !r.j.Done(stepCommitted) {
			if err := r.env.SetMark(ctx, MarkCommitted); err != nil {
				_ = r.hooks.Release(context.WithoutCancel(ctx))
				return err
			}
			r.j.Committed = true
			if err := r.save(ctx, stepCommitted, ""); err != nil {
				return err
			}
		}
	}
	// the lease holds for the time in which the store cannot be reached (a refused extension is an error: the run would not know how long it may go on)
	restore, err := r.env.ExtendLease(ctx, restoreWindowCover)
	if err != nil {
		return fmt.Errorf("extending the lease of the task for the part in which the system database is stopped: %w", err)
	}
	defer restore()
	// once the map group is promoted the store is the restored system database, which has no row of this task until Reconcile writes it: a renewal that finds none is not a
	// lost lease
	r.env.ExpectNoRow(true)
	defer r.env.ExpectNoRow(false)
	if !r.j.Done(stepStopped) {
		if err := r.stop(ctx); err != nil {
			return err
		}
	}
	// from here nothing reads the system database: the specification of the repository and the servers of the primaries are in the journal
	for _, step := range []string{restoreinst.StepPrepare, restoreinst.StepSwap} {
		if r.j.Done(step) {
			continue
		}
		if err := r.forEach(ctx, r.groups, step, nil); err != nil {
			return err
		}
		if err := r.save(ctx, step, ""); err != nil {
			return err
		}
	}
	if !r.j.Done(stepReplayed) {
		if err := r.replay(ctx); err != nil {
			return err
		}
	} else if r.resumed {
		if err := r.startAgain(ctx); err != nil {
			return err
		}
	}
	return r.promote(ctx)
}

func (r *rcRun) stop(ctx context.Context) error {
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	// Both are read now, while the system database answers, and kept in the journal for the steps after the stop.
	if _, err := r.servers(ctx); err != nil {
		return err
	}
	servers, err := r.t.Peers.Servers(ctx)
	if err != nil {
		return err
	}
	// every instance of every group, the standbys first on each server
	for _, g := range r.groups {
		for _, s := range servers {
			if _, err := r.t.Restore.RestoreStep(ctx, s, r.req(g, restoreinst.StepStop, spec)); err != nil && !strings.Contains(err.Error(), "no_instance_here") {
				return fmt.Errorf("stopping the instances of group %d on %s: %w", g.GroupID, s, err)
			}
		}
	}
	return r.save(ctx, stepStopped, "")
}

func (r *rcRun) replay(ctx context.Context) error {
	var reached []string
	if err := r.forEach(ctx, r.groups, restoreinst.StepStart, func(g restoreplan.GroupPlan, _ string, rep restoreinst.StepReply) {
		reached = append(reached, fmt.Sprintf("%d:%s", g.GroupID, rep.Reached))
	}); err != nil {
		return err
	}
	return r.save(ctx, stepReplayed, strings.Join(reached, ","))
}

// startAgain starts the restored instances of a run that goes on from the journal: a kingresd that was started again can have taken them down with it (a container does),
// and the promotion, and the list of the servers that it mirrors its mark to, need them. After a promotion mark an instance that is past its replay (promoted, and the run
// ended before it noted that) is left to the promotion to judge.
func (r *rcRun) startAgain(ctx context.Context) error {
	for _, g := range r.groups {
		if err := r.forEach(ctx, []restoreplan.GroupPlan{g}, restoreinst.StepStart, nil); err != nil {
			if len(r.j.Promoted) == 0 {
				return err
			}
			slog.Warn("a restored instance did not answer as a paused one when it was started again", "group", g.GroupID, "error", err)
		}
	}
	return nil
}

func (r *rcRun) promote(ctx context.Context) error {
	if !r.j.Done(stepPromoted) {
		// every server must hold the mark before any group is promoted
		ids := make([]int, 0, len(r.groups))
		for _, g := range r.groups {
			ids = append(ids, g.GroupID)
		}
		if err := r.markPromoted(ctx, ids...); err != nil {
			return err
		}
		var tl []string
		if err := r.forEach(ctx, promotionOrder(r.groups), restoreinst.StepPromote, func(g restoreplan.GroupPlan, _ string, rep restoreinst.StepReply) {
			tl = append(tl, fmt.Sprintf("%d:%d", g.GroupID, rep.Timeline))
		}); err != nil {
			return err
		}
		if err := r.save(ctx, stepPromoted, strings.Join(tl, ",")); err != nil {
			return err
		}
	}
	// the system database is the restored one from here: the task is written into it, so that its own records and the leader that comes after the managers restarted find it
	if err := r.hooks.Reconcile(ctx, r.in.RestoreID, r.own(rcStepWindow)); err != nil {
		return fmt.Errorf("reconciling the restored system database: %w", err)
	}
	return r.save(ctx, stepReconciled, "")
}

// WindowOpen says that the journal is that of a cluster restore in the part in which the system database does not answer or has no row of its task: stopped, and not yet
// reconciled. Such a restore has no task to resume; the kingresd of its executor goes on from the journal when it is started (ContinueWindow).
func WindowOpen(j restorestate.Journal) bool {
	return j.Kind == "cluster" && j.Done(stepStopped) && !j.Done(stepReconciled)
}

// ContinueWindow goes on with the part of a cluster restore in which the system database does not answer, from the journal of this server, after kingresd was started again in
// the middle of it (design 13.3: the executor continues from the journal; the task engine cannot, its store is stopped). It does nothing, and says so, when the journal shows
// that there is no such part to go on with: no restore, a restore of another kind, one that was not stopped yet (the task engine goes on with it from the system database,
// which answers), one that is past the part, or one whose executor is another server. When it has written the task of the restore into the restored system database, the
// leader that takes the task over after the lease goes on with the steps that follow.
//
// A restore that was rolled back with rollback-local is never continued: it is ended instead, once every server is rolled back (endRolledBack), and true then says that this
// call ended it.
func (t *Tasks) ContinueWindow(ctx context.Context) (bool, error) {
	j, ok, err := restorestate.ReadJournal(t.DataDir)
	if err != nil || !ok {
		return false, err
	}
	if handled, ended, err := t.endRolledBack(ctx, j); handled || err != nil {
		return ended, err
	}
	if j.Kind != "cluster" || j.TaskID == 0 || j.Executor != t.Self || !j.Done(stepStopped) || j.Done(stepReconciled) {
		return false, nil
	}
	var in RestoreClusterInput
	if err := json.Unmarshal(j.Input, &in); err != nil {
		return false, fmt.Errorf("the journal of the restore cannot be read: %w", err)
	}
	h, ok := t.Hooks.(ClusterHooks)
	if !ok || t.Restore == nil || t.Peers == nil {
		return false, nil
	}
	tk := task.Task{ID: j.TaskID, Kind: KindRestoreCluster, Input: j.Input, State: task.Running, Mark: MarkCommitted}
	env := task.NewDetachedEnv(tk, task.Lease{Holder: "restore-continue-" + t.Self, Epoch: 1})
	r := &rcRun{t: t, in: in, groups: append([]restoreplan.GroupPlan(nil), in.Plan.Groups...), j: j, hooks: h, env: env, resumed: true}
	sort.Slice(r.groups, func(i, k int) bool { return r.groups[i].GroupID < r.groups[k].GroupID })
	return true, r.window(WithHeld(ctx))
}

// restoreStepWaitFor is how long a step of a cluster restore waits for a server whose kingresd does not answer: after the claim step every kingresd was asked to exit and
// is started again by the unit, so the next step can reach a server before its kingresd is back.
var restoreStepWaitFor = 3 * time.Minute

// waitWorthy says that an error of a step is one that the passing of a few seconds mends: the server of the step cannot be reached (its kingresd is being started again), or
// its instance may not start before the lease of its group is held again (the lease manager of the restarted kingresd wins it, and the restore starts the instance after it).
func waitWorthy(err error) bool {
	m := err.Error()
	return strings.Contains(m, "cannot be reached") || strings.Contains(m, "may not start without a lease")
}

// restoreStepWait is RestoreStep that asks again every two seconds while waitWorthy says so, for restoreStepWaitFor.
func (t *Tasks) restoreStepWait(ctx context.Context, server string, req RestoreStepRequest) (restoreinst.StepReply, error) {
	end := time.Now().Add(restoreStepWaitFor)
	for {
		rep, err := t.Restore.RestoreStep(ctx, server, req)
		if err == nil || !waitWorthy(err) || time.Now().After(end) {
			return rep, err
		}
		select {
		case <-ctx.Done():
			return rep, err
		case <-time.After(2 * time.Second):
		}
	}
}
