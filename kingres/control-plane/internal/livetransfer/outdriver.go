// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The real Driver of the tasks (outtasks.go) over OutRun. Each step is one call of OutRun, or of a hook for what is not the engine's work: the preflight, the
// confirmations, the access rules of the cluster (pg_hba.conf of every instance) and the cut positions that the next step needs.

// RunFactory builds the OutRun of one transfer from its record: the identity, the tables, the groups with their endpoints, the secrets and the three
// adapters (Journal over the records, Source over the group primaries, Target over the saved connection). A cluster that has no credential store cannot
// build the Target and answers with the error of that.
type RunFactory interface {
	Open(ctx context.Context, transferID int64) (*OutRun, error)
}

// Hooks is what is not an OutRun call. Check serves the steps that read or confirm (preflight.*, prepare.recheck, cutover.confirm and the failover-slot
// task); Rules writes (apply) or removes the transfer rules of pg_hba.conf on every instance and reloads them; SaveCuts and LoadCuts keep the cut
// positions of cutover.point for cutover.waitslots, which may run on another leader.
type Hooks interface {
	Check(ctx context.Context, step StepID, in TaskInput) error
	Rules(ctx context.Context, in TaskInput, apply bool) error
	SaveCuts(ctx context.Context, transferID int64, cuts map[int]LSN) error
	LoadCuts(ctx context.Context, transferID int64) (map[int]LSN, error)
}

// The codes of the errors that the driver returns itself (the text names tables of this cluster and nothing of another server).
var (
	ErrVerificationFailed = errors.New("verification_failed")
	ErrNotLevel           = errors.New("cutover_not_level")
	ErrCleanupIncomplete  = errors.New("cleanup_incomplete")
	ErrObjectLost         = errors.New("object_lost")
	ErrNoHooks            = errors.New("livetransfer: the hooks of the steps are not available")
)

// RunDriver is the Driver over a factory and the hooks.
type RunDriver struct {
	Factory RunFactory
	Hooks   Hooks
	// Poll is how long the wait for the level sleeps between two reads (default five seconds) and Wait how long it waits in all (default thirty minutes,
	// liveTransfer.cutoverWaitMinutes); Sleep replaces the sleep (tests).
	Poll, Wait time.Duration
	Sleep      func(ctx context.Context, d time.Duration) error
	// OnCredential is told when a step could not use a secret (credential_missing or binding_mismatch), so that the transfer is paused with that detail; the step
	// still fails with the error (nil: nobody is told).
	OnCredential func(ctx context.Context, transferID int64, detail string)
	// OnEnded is called once a finish or an abandon teardown left nothing behind: the secrets of the transfer (the role password, a reserved rotation) are no
	// longer needed (review L5b). A failure is returned, so the step runs again; the removal is idempotent.
	OnEnded func(ctx context.Context, transferID int64) error
	// OnPrepareFailed is told when a step of the prepare ended with an error that is not about a secret (review N1): the transfer has roles, publications and slots on
	// the groups by then, and nothing would move it on. The hook ends it as failed so that the janitor removes what was made; the step still fails with the error.
	OnPrepareFailed func(ctx context.Context, transferID int64, step StepID, err error)
}

var _ Driver = (*RunDriver)(nil)

// StepHook is nil in a product build. The build of the cluster tests (the tag kingres_testhooks, which a release is never built with) sets it in cmd/kingresd so that a test
// can hold a step of a run before it opens its secrets (the pause for a missing secret only happens in a step).
var StepHook func(ctx context.Context, step StepID)

// StepPrepareRolesPreparing is the second point of the hook inside prepare.roles: after the transfer has moved to preparing and before the step opens anything else, so that a test
// can hold the step in the state in which a missing secret pauses the transfer (prepare.roles itself is held before the move, while the transfer is still ready).
const StepPrepareRolesPreparing StepID = "prepare.roles.preparing"

func (d *RunDriver) poll() time.Duration {
	if d.Poll > 0 {
		return d.Poll
	}
	return 5 * time.Second
}

func (d *RunDriver) wait() time.Duration {
	if d.Wait > 0 {
		return d.Wait
	}
	return 30 * time.Minute
}

func (d *RunDriver) sleep(ctx context.Context, t time.Duration) error {
	if d.Sleep != nil {
		return d.Sleep(ctx, t)
	}
	select {
	case <-time.After(t):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Do implements Driver.
func (d *RunDriver) Do(ctx context.Context, step StepID, in TaskInput) error {
	if h := StepHook; h != nil {
		h(ctx, step)
		// A hook that returned because the context ended must not let the real step run half-cancelled: the step stops here and the task stays as it was, resumable.
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	switch step {
	case StepPrepareRules, StepFinishRules, StepAbandonAccess:
		if d.Hooks == nil {
			return ErrNoHooks
		}
		return d.Hooks.Rules(ctx, in, step == StepPrepareRules)
	case StepCutPoint, StepCutWaitSlots, StepCutVerify, StepCutSequences, StepFinishSequences, StepFinishDigests, StepPrepareRoles, StepPrepareSource, StepPreparePush, StepFinishTeardown, StepAbandonTeardown:
		return d.onRun(ctx, step, in)
	}
	// preflight.*, prepare.recheck, cutover.confirm and failoverslots.apply
	if d.Hooks == nil {
		return ErrNoHooks
	}
	return d.Hooks.Check(ctx, step, in)
}

func (d *RunDriver) onRun(ctx context.Context, step StepID, in TaskInput) error {
	if d.Factory == nil {
		return Unavailable{}.Do(ctx, step, in)
	}
	openCtx := ctx
	if step == StepAbandonTeardown || step == StepFinishTeardown {
		openCtx = WithOptionalTarget(ctx)
	}
	run, err := d.Factory.Open(openCtx, in.TransferID)
	if err != nil {
		if detail := CredentialDetail(err); detail != "" && d.OnCredential != nil {
			d.OnCredential(ctx, in.TransferID, detail)
		}
		return err
	}
	defer CloseTarget(ctx, run)
	err = d.doStep(ctx, run, step, in)
	if err != nil && d.OnPrepareFailed != nil && (step == StepPrepareRoles || step == StepPrepareSource || step == StepPreparePush) && CredentialDetail(err) == "" {
		d.OnPrepareFailed(ctx, in.TransferID, step, &PrepareLeftError{Err: err, Left: leftOnTarget(ctx, run)})
	}
	return err
}

// doStep is the work of one step on an open run.
func (d *RunDriver) doStep(ctx context.Context, run *OutRun, step StepID, in TaskInput) error {
	switch step {
	case StepPrepareRoles:
		return run.PrepareRoles(ctx)
	case StepPrepareSource:
		return run.PrepareSource(ctx)
	case StepPreparePush:
		return run.PreparePush(ctx)
	case StepCutPoint:
		if d.Hooks == nil {
			return ErrNoHooks
		}
		cuts, err := run.Cut(ctx)
		if err != nil {
			return err
		}
		return d.Hooks.SaveCuts(ctx, in.TransferID, cuts)
	case StepCutWaitSlots:
		return d.waitLevel(ctx, run, in)
	case StepCutVerify, StepFinishDigests:
		mm, err := run.Compare(ctx)
		if err != nil {
			return err
		}
		if len(mm) > 0 {
			names := make([]string, len(mm))
			for i, m := range mm {
				names[i] = m.Table
			}
			return fmt.Errorf("%w: %s", ErrVerificationFailed, strings.Join(names, ", "))
		}
		return nil
	case StepCutSequences, StepFinishSequences:
		_, err := run.SyncSequences(ctx)
		return err
	case StepFinishTeardown:
		return d.ended(ctx, in, cleanupResult(run.Teardown(ctx, TeardownOptions{Finished: true})))
	case StepAbandonTeardown:
		return d.ended(ctx, in, cleanupResult(run.Teardown(ctx, TeardownOptions{RemoveTargetTables: in.RemoveTargetTables, DropUntracked: in.DropUntrackedSlots, TargetGone: in.TargetGone})))
	}
	return fmt.Errorf("livetransfer: no work for the step %s", step)
}

// ended runs OnEnded after a teardown that succeeded completely.
func (d *RunDriver) ended(ctx context.Context, in TaskInput, err error) error {
	if err != nil || d.OnEnded == nil {
		return err
	}
	return d.OnEnded(ctx, in.TransferID)
}

func cleanupResult(rem Remaining, err error) error {
	if err != nil {
		return err
	}
	if !rem.Empty() {
		// What is left is retried by the janitor and shown by the alert liveTransferCleanupLeft; the task pauses so that an administrator sees it.
		return fmt.Errorf("%w: %d slot(s) and %d target object(s)", ErrCleanupIncomplete, len(rem.Slots), len(rem.Target))
	}
	return nil
}

// waitLevel asks again until the target is level at the cut (rule R6) or the time is over. A read that fails is not the end of the wait: it counts as
// not level, and the last error is the one that is returned when the time is over.
func (d *RunDriver) waitLevel(ctx context.Context, run *OutRun, in TaskInput) error {
	if d.Hooks == nil {
		return ErrNoHooks
	}
	cuts, err := d.Hooks.LoadCuts(ctx, in.TransferID)
	if err != nil {
		return err
	}
	var waited time.Duration
	var last error = ErrNotLevel
	for {
		res, err := run.LevelNow(ctx, cuts)
		switch {
		case err != nil:
			last = err
		case res.Level:
			return nil
		default:
			last = fmt.Errorf("%w: %s", ErrNotLevel, strings.Join(res.Reasons, "; "))
		}
		if waited >= d.wait() {
			return last
		}
		if err := d.sleep(ctx, d.poll()); err != nil {
			return err
		}
		waited += d.poll()
	}
}

// RunRecover is the RecoverFor of the steps that make objects. After a crash the records may say planned for an object that exists: OutRun.Recover
// reconciles the records with the servers (an object that exists is marked created, the OID of a subscription is read again, a table that is not this
// transfer's is refused), and then the step runs again, because what exists is skipped and what does not is made (every object is made only once, rule R13).
// An object that the records call created and that is gone (a slot that someone dropped) is not made again silently: the task fails with ErrObjectLost, and
// the keeper's alert says which.
func RunRecover(f RunFactory) RecoverFor {
	return func(ctx context.Context, step StepID, in TaskInput) (bool, error) {
		if step != StepPrepareSource && step != StepPreparePush {
			return false, nil
		}
		run, err := f.Open(ctx, in.TransferID)
		if err != nil {
			return false, err
		}
		defer CloseTarget(ctx, run)
		rec, err := run.Recover(ctx)
		if err != nil {
			return false, err
		}
		if len(rec.Missing) > 0 {
			return false, fmt.Errorf("%w: %s", ErrObjectLost, strings.Join(rec.Missing, "; "))
		}
		return false, nil
	}
}

// RunJanitor is the Janitor over a factory: it opens the transfer and removes what is recorded and still there, without a change of its state, and says
// how many objects are still left that the janitor can act on. The tables of the target that a finished transfer or an abandon without removeTargetTables
// leaves are the administrator's and are not counted.
type RunJanitor struct {
	Factory RunFactory
	// Finished says whether the transfer ended as finished (the teardown of a finish never removes tables).
	Finished func(ctx context.Context, transferID int64) (bool, error)
}

// Pass implements Janitor.
func (j RunJanitor) Pass(ctx context.Context, transferID int64) (int, error) {
	run, err := j.Factory.Open(WithOptionalTarget(ctx), transferID)
	if err != nil {
		return 0, err
	}
	defer CloseTarget(ctx, run)
	fin := false
	if j.Finished != nil {
		if fin, err = j.Finished(ctx, transferID); err != nil {
			return 0, err
		}
	}
	rem, err := run.Teardown(ctx, TeardownOptions{Sweep: true, Finished: fin})
	if err != nil {
		return 0, err
	}
	objs, err := run.Journal.Objects(ctx)
	if err != nil {
		return 0, err
	}
	left := len(rem.Slots) + len(rem.Target)
	for _, o := range objs {
		if o.State == ObjLeft && !(o.Side == SideTarget && (isTargetObject(o.Kind) || o.Kind == KindSubscription)) {
			left++
		}
	}
	return left, nil
}

type targetOptionalKey struct{}

// WithOptionalTarget marks a context for the opening of a run whose work is the removal of what the transfer made: the target may be gone, and the groups are made
// safe whether or not it answers (review N2). The factory then builds a run whose target fails every call instead of failing to open.
func WithOptionalTarget(ctx context.Context) context.Context {
	return context.WithValue(ctx, targetOptionalKey{}, true)
}

// TargetOptional says whether the run is opened for a removal.
func TargetOptional(ctx context.Context) bool {
	v, _ := ctx.Value(targetOptionalKey{}).(bool)
	return v
}

// CloseTarget ends the session of the run's target, when it has one to end (review N6).
func CloseTarget(ctx context.Context, run *OutRun) {
	if run == nil {
		return
	}
	if c, ok := run.Target.(interface{ Close(context.Context) }); ok {
		c.Close(context.WithoutCancel(ctx))
	}
}

// ErrTargetGone is what a target that cannot be reached returns to every call.
var ErrTargetGone = errors.New("target_unreachable")

// PrepareLeftError is the error of a failed prepare with the objects it made on the target (tables, sequences, types, domains), which no teardown removes unless the
// abandon is asked to (review F5): the person is told what stays.
type PrepareLeftError struct {
	Err  error
	Left []string
}

func (e *PrepareLeftError) Error() string { return e.Err.Error() }
func (e *PrepareLeftError) Unwrap() error { return e.Err }

func leftOnTarget(ctx context.Context, run *OutRun) []string {
	objs, err := run.Journal.Objects(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, o := range objs {
		if o.Side == SideTarget && isTargetObject(o.Kind) && (o.State == ObjCreated || o.State == ObjPlanned) {
			out = append(out, o.Kind+" "+o.Name)
		}
	}
	return out
}
