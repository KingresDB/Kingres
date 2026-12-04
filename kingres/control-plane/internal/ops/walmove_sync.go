// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The synchronous set and the slot of a standby under a move (phase 20, design section 17: T-W5 and decision M29).
//
// A standby of a group that stops for the copy would make every commit of the group wait until the primary stops waiting for it, so the step before the
// stop takes it out of synchronous_standby_names by the decision the agent of the primary makes after its grace period, made at once, and the step after
// the start gives it back and waits until it is named again. While it is stopped its slot holds WAL back on the primary: the move is refused when the
// log that the slot could hold during the move reaches half of the limit at which the agent drops the slot, and is rolled back before its point of no
// return when the slot passes three quarters of it.

// WalSync reaches the server that runs the primary of a group (the internal call POST /standby/move-sync); nil: the synchronous set and the slot are not
// looked at (the step says so in its detail).
type WalSync interface {
	MoveSync(ctx context.Context, primaryServer string, req wire.WalSyncRequest) (wire.WalSyncAnswer, error)
}

// The pause reasons of a move that the leader sets. A reason is the head of the pause note, so that the term hook finds it again.
const (
	walPauseClaimed     = "claimedByLoop"
	walPauseUnreachable = "serverUnreachable"
	walPauseWarning     = "startedWithWarning"
)

// walPause pauses the task with a reason and a sentence.
func walPause(reason, text string) error {
	if text == "" {
		return task.Pause(reason)
	}
	return task.Pause(reason + ": " + text)
}

// walResumable says that the term hook resumes a move paused with this note (the server of the move answers again, or the poll loop took the task).
func walResumable(note string) bool {
	return strings.HasPrefix(note, walPauseClaimed) || strings.HasPrefix(note, walPauseUnreachable)
}

// walSyncOf is the standby instance of a move as its group sees it: the server that runs the primary of the group, and the request that names the standby.
type walSyncOf struct {
	o       *Ops
	primary string
	req     wire.WalSyncRequest
	// listed says that the standby was in the list when the move began: only then does the move wait for it to be back.
	listed bool
}

// syncOf finds the primary of the group of a standby instance of server; ok is false for a primary, for a cluster without the interface or for a group
// whose primary is not known.
func (o *Ops) syncOf(ctx context.Context, server string, in walMoveInstance) (*walSyncOf, bool) {
	if o.WalSync == nil || in.Role != "standby" || in.Group <= 0 {
		return nil, false
	}
	topo, err := o.topology().Instances(ctx)
	if err != nil {
		return nil, false
	}
	for _, t := range topo {
		if t.Role == "primary" && t.Group == in.Group && t.Server != "" {
			return &walSyncOf{o: o, primary: t.Server, req: wire.WalSyncRequest{Group: int32(in.Group), Server: server, Instance: in.ID}}, true
		}
	}
	return nil, false
}

func (s *walSyncOf) ask(ctx context.Context, action wire.WalSyncAction, ttl time.Duration) (wire.WalSyncAnswer, error) {
	r := s.req
	r.Action, r.TTLMs = action, ttl.Milliseconds()
	a, err := s.o.WalSync.MoveSync(ctx, s.primary, r)
	if err == nil && !a.Found {
		return a, fmt.Errorf("the server %s does not know the standby", s.primary)
	}
	return a, err
}

func (o *Ops) walSyncWait() time.Duration {
	if o.walSyncWaitFor > 0 {
		return o.walSyncWaitFor
	}
	return time.Minute
}

func (o *Ops) walBackWait() time.Duration {
	if o.walBackWaitFor > 0 {
		return o.walBackWaitFor
	}
	return 3 * time.Minute
}

func (o *Ops) walRateWindow() time.Duration {
	if o.walRateWindowFor > 0 {
		return o.walRateWindowFor
	}
	return time.Minute
}

// release takes the standby out of the synchronous set before the stop and waits (for walSyncWait) until the primary no longer names it. A release that
// cannot be made is a note in the detail, not a refusal: the agent empties the list by itself after its grace period, and the commits wait that long.
func (s *walSyncOf) release(ctx context.Context, env *task.Env, ttl time.Duration) {
	a, err := s.ask(ctx, wire.WalSyncState, 0)
	if err != nil {
		_ = env.SetDetail(ctx, fmt.Sprintf("The synchronous set of the group was not changed (%v): the commits of the group wait for the standby until the grace period of the agent ends.", err))
		return
	}
	s.listed = a.Listed
	if !a.Listed {
		return
	}
	if a, err = s.ask(ctx, wire.WalSyncRelease, ttl); err != nil {
		_ = env.SetDetail(ctx, fmt.Sprintf("The standby could not be taken out of the synchronous set (%v).", err))
		return
	}
	deadline := time.Now().Add(s.o.walSyncWait())
	for a.Listed && time.Now().Before(deadline) && ctx.Err() == nil {
		time.Sleep(s.o.walPoll())
		if a, err = s.ask(ctx, wire.WalSyncState, 0); err != nil {
			return
		}
	}
}

// restore ends the release.
func (s *walSyncOf) restore(ctx context.Context) {
	_, _ = s.ask(context.WithoutCancel(ctx), wire.WalSyncRestore, 0)
}

// waitBack waits until the primary names the standby again and it streams; the sentence it returns says what did not come back (the caller pauses with
// the reason startedWithWarning; nothing is undone).
func (s *walSyncOf) waitBack(ctx context.Context) string {
	if !s.listed {
		return ""
	}
	deadline := time.Now().Add(s.o.walBackWait())
	for {
		a, err := s.ask(ctx, wire.WalSyncState, 0)
		if err == nil && a.Listed && a.Streaming {
			return ""
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			why := "the primary does not name it"
			if err != nil {
				why = err.Error()
			} else if a.Listed {
				why = "it does not stream"
			}
			return fmt.Sprintf("The standby is not back in the synchronous set of its group after the move (%s).", why)
		}
		time.Sleep(s.o.walPoll())
	}
}

// slotPassed says that the slot of the standby holds back more than three quarters of the limit at which the agent drops it (the move is rolled back
// before its point of no return when this is true).
func (s *walSyncOf) slotPassed(ctx context.Context) (retained, limit int64, passed bool) {
	a, err := s.ask(ctx, wire.WalSyncState, 0)
	if err != nil || a.SlotLimitBytes <= 0 {
		return 0, 0, false
	}
	return a.RetainedBytes, a.SlotLimitBytes, a.RetainedBytes > a.SlotLimitBytes/4*3
}

// checkSlotRisk is the part of the step Check the plan that measures the slot rule of M29 for every standby instance of the server: the WAL rate of the
// primary of its group (two readings of the flushed position a window apart) times the estimated stop time (the size of its pg_wal over the measured
// copy rate of the root, plus a minute), plus what the slot holds now, must stay under half of the limit. It returns wal_move_slot_risk with the figures
// otherwise, before any stop. A reading that cannot be made leaves that standby unmeasured (it is said in the detail); the watch during the move still
// applies to it.
func (o *Ops) checkSlotRisk(ctx context.Context, env *task.Env, remote WalRemote, server string, list []walMoveInstance) error {
	type target struct {
		in    walMoveInstance
		s     *walSyncOf
		first wire.WalSyncAnswer
	}
	var ts []target
	for _, in := range list {
		if s, ok := o.syncOf(ctx, server, in); ok {
			if a, err := s.ask(ctx, wire.WalSyncState, 0); err == nil {
				ts = append(ts, target{in: in, s: s, first: a})
			}
		}
	}
	if len(ts) == 0 {
		return nil
	}
	window := o.walRateWindow()
	start := time.Now()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(window):
	}
	elapsed := time.Since(start).Seconds()
	probe, perr := remote.WalMove(ctx, server, wire.WalMoveRequest{Phase: wire.WalMoveProbe, InstanceID: ts[0].in.ID})
	var notes []string
	for _, t := range ts {
		second, err := t.s.ask(ctx, wire.WalSyncState, 0)
		if err != nil || perr != nil || probe.CopyRate <= 0 {
			notes = append(notes, fmt.Sprintf("instance %d: not measured", t.in.ID))
			continue
		}
		ins, err := remote.WalMove(ctx, server, wire.WalMoveRequest{Phase: wire.WalMoveInspect, InstanceID: t.in.ID})
		if err != nil || ins.WalBytes == nil {
			notes = append(notes, fmt.Sprintf("instance %d: not measured", t.in.ID))
			continue
		}
		rate := float64(second.FlushBytes-t.first.FlushBytes) / elapsed // bytes of WAL per second on the primary
		if rate < 0 {
			rate = 0
		}
		stop := float64(*ins.WalBytes)/float64(probe.CopyRate) + 60
		risk := float64(second.RetainedBytes) + rate*stop
		if second.SlotLimitBytes > 0 && risk > float64(second.SlotLimitBytes)/2 {
			return walFail(CodeWalMoveSlotRisk, "The slot of the standby (instance %d, group %d) could hold %d bytes of the WAL of its primary during the move: it holds %d now, the primary writes %d bytes a second, and the stop is estimated at %d seconds (%d bytes of pg_wal at %d bytes a second, and a minute). That is above half of %d, the limit at which the slot is dropped and the standby is rebuilt. Move the WAL when the primary writes less, or when the standby has less to catch up.",
				t.in.ID, t.in.Group, int64(risk), second.RetainedBytes, int64(rate), int64(stop), *ins.WalBytes, probe.CopyRate, second.SlotLimitBytes)
		}
	}
	if len(notes) > 0 {
		_ = env.SetDetail(ctx, "The slot rule could not be measured for: "+strings.Join(notes, "; ")+".")
	}
	return nil
}

// ResumeWalMoves is the term hook of a move (design section 9, point 2): it resumes every move that paused because the poll loop took its task or
// because its server did not answer, once its server answers, and runs it in a goroutine of the phase. It is not gated by a switch, because it only
// finishes what an administrator started, and it runs every ten seconds, which is also the retry of a resume that the poll loop took again (M16).
func (o *Ops) ResumeWalMoves(ctx context.Context) error {
	eng := o.Engine()
	if eng == nil || o.Wal == nil {
		return nil
	}
	tasks, err := eng.List(ctx, 100)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t.Kind != KindWalMove || t.State != task.Paused || !walResumable(t.Detail) {
			continue
		}
		// The server answers again: a cheap read that opens no session.
		if _, err := o.Wal.WalCheck(ctx, t.SubjectID, wire.WalCheckRequest{Directory: walcheck.Root}); err != nil {
			continue
		}
		if err := eng.Resume(ctx, t.ID); err != nil {
			continue // somebody ran it already
		}
		o.runResumedWalMove(eng, t.ID)
	}
	return nil
}

// runResumedWalMove runs a move that was just resumed in a goroutine of the phase (the step needs a run that the poll loop of the engine did not start).
func (o *Ops) runResumedWalMove(eng *task.Engine, id int64) {
	o.Go(func() {
		if err := eng.RunNow(withDetached(o.bg()), id, nil); err != nil && o.bg().Err() == nil && o.Log != nil {
			o.Log.Warn("a resumed WAL move ended with an error", "task", id, "error", err)
		}
	})
}

// resumeWalMove is resumeTask for a paused wal.move (the operator's resume of the pauses startedWithWarning and stopWaitExceeded, which the term hook leaves
// alone, and a resume by hand of the others). The step is entered again: it prepares (a no-op for its own move), asks the server to run, and the server goes on
// from the phase in its state file, so a cause that still holds brings the same pause again (a stop that does not end waits its time out and pauses with
// stopWaitExceeded; nothing is undone). A move whose server does not answer is refused: the step could do nothing, and the hook resumes it when it answers.
func (o *Ops) resumeWalMove(ctx context.Context, t task.Task) (task.Task, error) {
	eng := o.Engine()
	if t.State != task.Paused {
		return task.Task{}, problem.New(problem.OperationInProgress, "The task is not paused.")
	}
	if o.Wal == nil {
		return task.Task{}, problem.New(problem.UnsupportedOp, "This server cannot reach the WAL directory of a server.")
	}
	if _, err := o.Wal.WalCheck(ctx, t.SubjectID, wire.WalCheckRequest{Directory: walcheck.Root}); err != nil {
		return task.Task{}, problem.New(problem.ServiceUnavailable, "The server of the move does not answer now; the move is resumed by itself when it does.").WithRetryAfter(10)
	}
	if err := eng.Resume(ctx, t.ID); err != nil {
		if errors.Is(err, task.ErrNotPaused) {
			return task.Task{}, problem.New(problem.OperationInProgress, "The task is not paused.")
		}
		return task.Task{}, err
	}
	o.runResumedWalMove(eng, t.ID)
	return eng.Get(ctx, t.ID)
}
