// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// KeeperJobName is the name of the job of the keeper in the scheduler of the manager leader.
const KeeperJobName = "warmup.keeper"

// KeeperPass is what one tick of a keeper that is on does (the planner and the passes of the keeper are built in a later step; until then
// it is nil and the tick only keeps the loop honest).
type KeeperPass func(ctx context.Context, term scheduler.Term, s Settings) error

// KeeperJobOn says whether the job of the keeper has work: the keeper part, or the part autoPrewarm (the light probe that stores the state of the
// automatic prewarm for getAutoPrewarm; coordinator decision of step 11), is on together with the master switch.
func KeeperJobOn(s Settings) (keeper, probe bool) {
	return s.PartEnabled(PartKeeper), s.PartEnabled(PartAutoPrewarm)
}

// checkJob reads the settings fresh and answers for the job: On when the keeper part or the part autoPrewarm is on.
func checkJob(ctx context.Context, r *Reader) (State, Settings, error) {
	s, err := r.Read(ctx)
	if err != nil {
		return Unreadable, s, err
	}
	if k, p := KeeperJobOn(s); k || p {
		return On, s, nil
	}
	return Off, s, nil
}

// KeeperJob is the job of the keeper (rule 1 of the design, points 2 and 3):
//
//   - its Gate reads the settings fresh: the job is dormant (no goroutine, no timer, no pass) while the master switch is off or neither the keeper
//     switch nor the switch of the automatic prewarm reads on; the scheduler evaluates the gate when a term starts, before it starts any loop, and
//     at every Reconcile;
//   - a gate that cannot be read is an error, which the scheduler does not take for "off": a job that is not running is started (so one failed
//     read never leaves the keeper dormant for a term while the setting says on) and a running one is not stopped;
//   - every tick reads the settings first. A read that says off ends the tick at once and asks for a Reconcile, which stops the loop (a write
//     and a change of the leader at the same moment); a read that fails does nothing and the loop stays.
//
// The passes of the keeper themselves need the keeper part: when only autoPrewarm is on the tick runs probe (the light probe and its store), never
// pass. pass and probe may be nil. reconcile is the Reconcile of the scheduler.
func KeeperJob(r *Reader, every time.Duration, reconcile func(context.Context), pass, probe KeeperPass) scheduler.Job {
	return scheduler.Job{
		Name: KeeperJobName, Every: every, Jitter: 0.1,
		Gate: func(ctx context.Context) (bool, error) {
			st, _, err := checkJob(ctx, r)
			switch st {
			case On:
				return true, nil
			case Off:
				return false, nil
			}
			return false, err
		},
		Run: func(ctx context.Context, term scheduler.Term) error {
			st, s, err := checkJob(ctx, r)
			switch st {
			case Off:
				if reconcile != nil {
					reconcile(ctx)
				}
				return nil
			case Unreadable:
				return err
			}
			if s.Paused(r.now()) {
				return nil
			}
			run := probe
			if s.PartEnabled(PartKeeper) {
				run = pass
			}
			if run == nil {
				return nil
			}
			return run(ctx, term, s)
		},
	}
}
