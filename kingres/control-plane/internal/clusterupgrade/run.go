// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterupgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The names of the steps. FROZEN (see the package comment): the per-server names are these words followed by " server " and the server id.
const (
	StepPreflight        = "Preflight"
	StepReceive          = "Receive and verify on server "
	StepRestorePoint     = "Take a restore point"
	StepRoutingOff       = "Switch the routing settings off"
	StepInstall          = "Install on server "
	StepAwaitImage       = "Await image on server "
	StepWait             = "Wait for server "
	StepMigrate          = "Migrate the system database"
	StepExtensions       = "Update the extensions"
	StepRoutingBack      = "Switch the routing settings back"
	StepVisibility       = "Restore the atomic visibility modes"
	StepPrimaries        = "Restore the preferred primaries"
	StepFinalCheck       = "Final check"
	StepCleanStore       = "Clean the store"
	markCommittedPrefix  = "committed:"
	committedNote        = "The upgrade has passed the point of no return: the extensions are being updated. It is paused, not failed and not undone. Resume it, or end it with the cancel of the upgrade, which only records a note."
	committedCanceled    = "The upgrade was abandoned after the point of no return. Nothing was undone: the servers are at the new version and the extensions may be partly updated. The state of the cluster stays mixed until the versions agree and the check is clean."
	unfixableTimeoutText = "did not come back"
)

// StepNames is the frozen step list for an input, in order: Preflight, one "Receive and verify" for every server, the restore point, the routing settings off, an
// "Install" and a "Wait" for every server in the order of the input, and then the tail.
func StepNames(in Input) []string {
	if in.IsImage() {
		return stepNamesImage(in)
	}
	names := []string{StepPreflight}
	for _, s := range in.Servers {
		names = append(names, StepReceive+s.ID)
	}
	names = append(names, StepRestorePoint, StepRoutingOff)
	for _, s := range in.Servers {
		names = append(names, StepInstall+s.ID, StepWait+s.ID)
	}
	return append(names, StepMigrate, StepExtensions, StepRoutingBack, StepVisibility, StepPrimaries, StepFinalCheck, StepCleanStore)
}

// stepNamesImage is the frozen step list of an image run (testdata/steps-image.golden): no receive, and an await where the package run installs.
func stepNamesImage(in Input) []string {
	names := []string{StepPreflight, StepRestorePoint, StepRoutingOff}
	for _, s := range in.Servers {
		names = append(names, StepAwaitImage+s.ID, StepWait+s.ID)
	}
	return append(names, StepMigrate, StepExtensions, StepRoutingBack, StepVisibility, StepPrimaries, StepFinalCheck, StepCleanStore)
}

// Definition builds the definition of the task kind. The steps depend on the input only (the same input gives the same list), as the engine requires of a Dynamic
// definition.
func Definition(d Deps) task.Definition { return definition(d, Kind) }

// DefinitionImage is the definition of the kind KindImage: the same steps and rules, the list of stepNamesImage.
func DefinitionImage(d Deps) task.Definition { return definition(d, KindImage) }

func definition(d Deps, kind string) task.Definition {
	if d.Timing == (Timing{}) {
		d.Timing = DefaultTiming()
	}
	if d.Clock.Now == nil || d.Clock.Sleep == nil {
		d.Clock = RealClock()
	}
	return task.Definition{
		Kind: kind,
		Dynamic: func(raw json.RawMessage) ([]task.Step, error) {
			in, err := ParseInput(raw)
			if err != nil {
				return nil, err
			}
			if in.IsImage() != (kind == KindImage) {
				return nil, fmt.Errorf("the input of a run of kind %s has the variant %q", kind, in.Variant)
			}
			return (&run{d: d, in: in}).steps(), nil
		},
		// A cancel that comes after the point of no return pauses the task instead of ending it (Committed); before it the cancel ends the run, and the REST
		// layer decides what the cluster state is (it stays mixed once a server was installed). OnFail touches nothing.
		// A run that ends before its first install puts back what its early steps changed (the routing settings); after the point of no return the engine runs nothing.
		OnFail: func(ctx context.Context, _ task.Task) {
			if a, ok := d.Cluster.(interface{ Abandon(context.Context) error }); ok {
				_ = a.Abandon(ctx)
			}
		},
		Committed:    committed,
		CanceledNote: func(context.Context, task.Task) string { return committedCanceled },
	}
}

// ParseInput reads and validates the input of a task.
func ParseInput(raw json.RawMessage) (Input, error) {
	var in Input
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, fmt.Errorf("the input of the upgrade is not valid: %w", err)
	}
	return in, in.Validate()
}

// committed is the guard of the engine: a run whose mark says that the extension update began is never failed or cancelled by the engine.
func committed(t task.Task) (string, bool) {
	if strings.HasPrefix(t.Mark, markCommittedPrefix) || t.Mark == task.MarkUnreadable {
		return committedNote, true
	}
	return "", false
}

// run is the state of one run of the step list: the input and the dependencies. It has no state of its own that survives a step; what has to is in the cluster or in
// the task's mark.
type run struct {
	d  Deps
	in Input
}

// A wait does not hold the polling loop of the task engine: it ends the step with task.Later and the step runs again a poll later, on this server or on another one (the loop of
// the engine of another server may claim the task). The start of a wait therefore lives in the durable state of the task, not on the stack of the step and not in the memory of a
// process: the detail of the task, which task.Later records, ends with a stamp "[wait <kind>/<id> began <time>]" that the next read of the same wait finds in the task it claimed.
// A stamp of another wait (another step or another server) is not this wait's, and a pause or a resume replaces the detail, so a resumed run gives the server the whole timeout
// again. Nothing is kept in memory, so there is nothing to leak when a task is cancelled or loses its lease. If the detail cannot be recorded the wait begins again at each read
// (the engine logs it); the timeout then does not fire, which is the safe side.
var waitStampRE = regexp.MustCompile(`\[wait (\S+) began (\S+)\]\s*$`)

// waitStamp is the stamp of the wait wk in the detail of the task, when the detail ends with one that is this wait's and can be read. A stamp that cannot be read is logged:
// the wait is then written a new one by the Later of the same cycle, so that the next cycle has a bound.
func waitStamp(env *task.Env, wk string) (time.Time, bool) {
	m := waitStampRE.FindStringSubmatch(env.Task.Detail)
	if m == nil || m[1] != wk {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, m[2])
	if err != nil {
		slog.Warn("the stamp of a wait of the upgrade run cannot be read; the wait begins again now", "task", env.Task.ID, "wait", wk, "stamp", m[2])
		return time.Time{}, false
	}
	return t, true
}

// waitSince is the start of the wait wk: the stamp in the detail of the task when it is this wait's, otherwise now. A stamp in the future (the clocks of two servers differ)
// counts as now, so that a skewed clock cannot make a wait longer than the timeout.
func (r *run) waitSince(env *task.Env, wk string) time.Time {
	now := r.d.Clock.Now()
	if t, ok := waitStamp(env, wk); ok && !t.After(now) {
		return t
	}
	return now
}

// later ends a wait step for one poll: the loop of the engine goes on to claim the tasks that the wait may depend on (the failover of a group that this run waits for is one of
// them), and the step runs again after the poll time. The reason ends with the stamp of the wait.
func (r *run) later(wk string, since time.Time, reason string) error {
	// the engine keeps 2000 bytes of a detail: a long reason is cut (on a character) so that the stamp at the end always fits
	if len(reason) > 1500 {
		reason = strings.ToValidUTF8(reason[:1500], "")
	}
	return task.Later(r.d.Timing.Poll, fmt.Sprintf("%s [wait %s began %s]", reason, wk, since.UTC().Format(time.RFC3339)))
}

func (r *run) steps() []task.Step {
	var out []task.Step
	add := func(name string, f func(ctx context.Context, env *task.Env) error) {
		out = append(out, task.Step{Name: name, Run: f})
	}
	add(StepPreflight, r.preflight)
	if !r.in.IsImage() {
		for _, s := range r.in.Servers {
			s := s
			add(StepReceive+s.ID, func(ctx context.Context, env *task.Env) error { return r.receive(ctx, env, s) })
		}
	}
	add(StepRestorePoint, func(ctx context.Context, env *task.Env) error { return r.d.Cluster.RestorePoint(ctx) })
	add(StepRoutingOff, func(ctx context.Context, env *task.Env) error { return r.d.Cluster.SwitchRoutingOff(ctx, r.in) })
	for i, s := range r.in.Servers {
		i, s := i, s
		if r.in.IsImage() {
			add(StepAwaitImage+s.ID, func(ctx context.Context, env *task.Env) error { return r.awaitImage(ctx, env, i, s) })
		} else {
			add(StepInstall+s.ID, func(ctx context.Context, env *task.Env) error { return r.install(ctx, env, i, s) })
		}
		add(StepWait+s.ID, func(ctx context.Context, env *task.Env) error { return r.wait(ctx, env, s) })
	}
	add(StepMigrate, r.migrate)
	add(StepExtensions, r.extensions)
	add(StepRoutingBack, func(ctx context.Context, env *task.Env) error { return r.d.Cluster.RestoreRouting(ctx) })
	add(StepVisibility, r.visibility)
	add(StepPrimaries, r.primaries)
	add(StepFinalCheck, r.finalCheck)
	add(StepCleanStore, func(ctx context.Context, env *task.Env) error { return r.d.Cluster.CleanStore(ctx) })
	for i := range out {
		inner, name := out[i].Run, out[i].Name
		out[i].Run = func(ctx context.Context, env *task.Env) error {
			// the real backend reads the run it serves (the target version, the servers) from the context: the methods of Cluster that take no input need it
			ctx = WithInput(ctx, r.in)
			if want, err := r.d.Cluster.PauseRequested(ctx); err == nil && want {
				if err := r.d.Cluster.ClearPauseRequest(ctx); err != nil {
					return fmt.Errorf("clearing the request to pause: %w", err)
				}
				return task.Pause("paused at the request of an administrator, before the step \"" + name + "\". Resume to go on.")
			}
			if h := StepHook; h != nil {
				h(ctx, name)
			}
			return inner(ctx, env)
		}
	}
	return out
}

// preflight is step 1: the checks again, now authoritative, and the audit event of the start. A blocked check ends the run before anything was done.
func (r *run) preflight(ctx context.Context, env *task.Env) error {
	checks, err := r.d.Cluster.Preflight(ctx, r.in)
	if err != nil {
		return fmt.Errorf("the preflight could not run: %w", err)
	}
	var blocked []string
	for _, c := range checks {
		if c.Status == CheckBlocked {
			blocked = append(blocked, c.ID+": "+c.Reason)
		}
	}
	if len(blocked) > 0 {
		return fail(CodeBlocked, "the preflight blocks the upgrade: %s", strings.Join(blocked, "; "))
	}
	return r.d.Cluster.RecordStart(ctx, env.Task.ID, r.in)
}

// receive is the verification of the set on one server. Nothing is installed; a refusal stops the run before the first install.
func (r *run) receive(ctx context.Context, env *task.Env, s Server) error {
	return r.helperCall(ctx, s, func() error { return r.d.Cluster.Verify(ctx, s) })
}

// helperCall calls the helper and applies the rules of the design to its refusals (section 9, "what the console and the task do with the refusals of the copy
// phase"): E_BUSY and E_TIMEOUT are waited out, asked again after a doubling delay at most Tries times, and then the run pauses; E_HASH is a damaged file and ends the run
// with a code of its own; a refusal that an operator fixes on the server pauses the run with the reason; any other refusal ends the run. An error that is not a refusal
// of the helper (a transport error) is returned to the caller, which decides.
func (r *run) helperCall(ctx context.Context, s Server, call func() error) error {
	delay := r.d.Timing.BackoffStart
	for try := 1; ; try++ {
		err := call()
		if err == nil {
			return nil
		}
		he, ok := asHelper(err)
		if !ok {
			return err
		}
		switch {
		case he.Code == CodeHash:
			return fail(CodeHashMismatch, "a file of the set of server %s is damaged in the store (%s): fetch or upload the release again; nothing was installed", s.ID, he.Msg)
		case retryable[he.Code]:
			if try >= r.d.Timing.Tries {
				return task.Pause(fmt.Sprintf("the helper of server %s is %s after %d tries (%s: %s). Resume the run when it is free.", s.ID, busyWords(he.Code), try, he.Code, he.Msg))
			}
			if err := r.d.Clock.Sleep(ctx, delay); err != nil {
				return err
			}
			if delay *= 2; delay > r.d.Timing.BackoffMax {
				delay = r.d.Timing.BackoffMax
			}
		case operatorFixable[he.Code]:
			return task.Pause(fmt.Sprintf("the helper of server %s refused (%s): %s. Fix it on the server, then resume the run.", s.ID, he.Code, he.Msg))
		default:
			return fail(CodeInstallFailed, "%s", he.Error())
		}
	}
}

func busyWords(code string) string {
	if code == CodeTimeout {
		return "too slow to copy a file (the store of the server may be slow or the file damaged)"
	}
	return "busy copying files"
}

// install is the install on one server. A step first asks the helper for the state of its key: done skips the install, running waits (the leader's own install restarts the
// kingresd that asks), interrupted pauses with the instruction, anything else starts the install. The state of the cluster becomes mixed before the first install.
func (r *run) install(ctx context.Context, env *task.Env, position int, s Server) error {
	key := RequestKey(env.Task.ID, position, s.ID)
	// The step runs again after each wait of one poll (task.Later), on this server or on another. Once the install was sent, the detail of the task carries the stamp of this wait
	// (only awaitInstall writes it, and only after the call of Install), and the step goes on in the wait and nowhere else: a status that cannot be read, or that the helper does
	// not know after its own restart by the package, is waited out until the timeout, as the loop of the step did before, and the install is never started a second time. A pause
	// or a resume replaces the detail, so a resumed step begins at the top and asks the helper.
	if _, sent := waitStamp(env, waitKey("install", s.ID)); sent {
		return r.awaitInstall(ctx, env, s, key)
	}
	var st string
	if err := r.helperCall(ctx, s, func() (e error) { st, e = r.d.Cluster.InstallStatus(ctx, s, key); return e }); err != nil {
		return fmt.Errorf("asking server %s about its install: %w", s.ID, err)
	}
	switch st {
	case InstallDone:
		return nil
	case InstallRunning:
		return r.awaitInstall(ctx, env, s, key)
	case InstallInterrupted:
		return task.Pause(fmt.Sprintf("the install on server %s was interrupted. Run `kingres-upgrade-helper recover` as root on that server, then resume the run.", s.ID))
	}
	// A cancel that came while the state of the key was being read (the call can take long) is taken here, before anything is installed or marked: the step is not one that a cancel
	// interrupts, and an install that has not begun must not begin after the administrator cancelled the run.
	if env.CancelRequested(ctx) && !strings.HasPrefix(env.Task.Mark, markCommittedPrefix) {
		return &failure{code: task.CodeCanceled, msg: "the run was canceled before the install on server " + s.ID + " began"}
	}
	if err := r.leaderOrder(ctx, env, position, s); err != nil {
		return err
	}
	// A server that is stopped on purpose is not started, and not upgraded behind the operator's back: the run waits for the operator.
	// A mark that cannot be read is not "not stopped": a server whose service the operator stopped answers nothing, which is exactly when this must not go on.
	h, herr := r.d.Cluster.Observe(ctx, s)
	switch {
	case herr != nil:
		return task.Pause(fmt.Sprintf("cannot read whether server %s was stopped on purpose (%v). Nothing was installed. Resume when the server answers.", s.ID, herr))
	case h.StoppedOnPurpose:
		return task.Pause(fmt.Sprintf("server %s is stopped on purpose. An upgrade does not start it. Start it, then resume the run.", s.ID))
	case !h.Reachable:
		return task.Pause(fmt.Sprintf("server %s does not answer, so it is not known whether it was stopped on purpose. Nothing was installed. Resume when it answers.", s.ID))
	}
	if err := r.d.Cluster.MarkMixed(ctx, r.in.Version); err != nil {
		return fmt.Errorf("recording the state of the cluster: %w", err)
	}
	if err := r.helperCall(ctx, s, func() error { return r.d.Cluster.Install(ctx, s, key) }); err != nil {
		var pe *task.PauseError
		var fe *failure
		if errors.As(err, &pe) || errors.As(err, &fe) {
			return err
		}
		// Not a refusal: the call broke (the leader's own server restarts the kingresd that asked). The helper goes on without it; its state says what happened.
	}
	return r.awaitInstall(ctx, env, s, key)
}

// waitKey names one wait of the run: its kind and the server (or the check) it waits for.
func waitKey(kind, id string) string { return kind + "/" + id }

// awaitInstall reads the state of the key once. While the install runs it ends the step with a wait of one poll (task.Later): the loop of the task engine is free meanwhile (a
// task that only the poll can claim, such as the failover of a group that the run waits for, must not wait behind this step), and the step asks again a poll later. The wait
// is bounded from the first read.
func (r *run) awaitInstall(ctx context.Context, env *task.Env, s Server, key string) error {
	wk := waitKey("install", s.ID)
	since := r.waitSince(env, wk)
	st, err := r.d.Cluster.InstallStatus(ctx, s, key)
	if err == nil {
		switch st {
		case InstallDone:
			return nil
		case InstallInterrupted:
			return task.Pause(fmt.Sprintf("the install on server %s was interrupted. Run `kingres-upgrade-helper recover` as root on that server, then resume the run.", s.ID))
		case InstallFailed:
			return fail(CodeInstallFailed, "the install on server %s failed; see the install log of its helper", s.ID)
		}
	} else if he, ok := asHelper(err); ok && !retryable[he.Code] {
		return fail(CodeInstallFailed, "%s", he.Error())
	}
	if !r.d.Clock.Now().Before(since.Add(r.d.Timing.WaitTimeout)) {
		return task.Pause(fmt.Sprintf("the install on server %s has not ended after %s. Look at its helper, then resume the run.", s.ID, r.d.Timing.WaitTimeout))
	}
	return r.later(wk, since, fmt.Sprintf("waiting for the install on server %s to end", s.ID))
}

// wait is the step after an install: the server is back as the design requires (every instance running, the standbys in sync, its kingresd at the target, its leases held),
// read from the server. A server that was stopped on purpose is never started: the run pauses. It reads once and, when the server is not back, ends the step with a wait of one
// poll (task.Later), so that the loop of the engine is free to claim other tasks meanwhile (the failover of the group that this very wait depends on is one); the wait is bounded
// from the first read.
func (r *run) wait(ctx context.Context, env *task.Env, s Server) error {
	wk := waitKey("wait", s.ID)
	since := r.waitSince(env, wk)
	last := ""
	h, err := r.d.Cluster.Observe(ctx, s)
	switch {
	case err != nil:
		last = err.Error()
	case h.StoppedOnPurpose:
		return task.Pause(fmt.Sprintf("server %s is stopped on purpose. An upgrade does not start it. Start it, then resume the run.", s.ID))
	case h.Ready():
		return nil
	default:
		last = h.Detail
	}
	if !r.d.Clock.Now().Before(since.Add(r.d.Timing.WaitTimeout)) {
		return task.Pause(fmt.Sprintf("server %s %s within %s (%s). The next server is not touched. Look at it, then resume the run.", s.ID, unfixableTimeoutText, r.d.Timing.WaitTimeout, last))
	}
	return r.later(wk, since, fmt.Sprintf("waiting for server %s: %s", s.ID, last))
}

// migrate is the migration of the system database, after the last install and before any step that uses the new schema, on the current primary of group 0.
func (r *run) migrate(ctx context.Context, env *task.Env) error {
	v, err := r.d.Cluster.MigrateSystem(ctx)
	if err != nil {
		// A failover of group 0 or a primary that is not there yet is a wait, not the end of a cluster that is fully installed and mixed: the run pauses and the step runs again.
		return task.Pause(fmt.Sprintf("the system database could not be migrated (%v). Nothing else was changed. Resume to try again.", err))
	}
	if v != r.in.SysdbVersion {
		return fail(CodeSchemaMismatch, "the system database is at schema version %d after the migration, the release needs %d", v, r.in.SysdbVersion)
	}
	return nil
}

// extensions marks the point of no return and updates the extensions. The mark is written immediately before the first ALTER EXTENSION, in the same step, and Env.SetMark reads it back and fails if the store does not hold it;
// from then on the engine never fails or cancels the task (Committed). A resume finds the mark and goes on: the update is idempotent.
func (r *run) extensions(ctx context.Context, env *task.Env) error {
	if !strings.HasPrefix(env.Task.Mark, markCommittedPrefix) {
		if err := env.SetMark(ctx, markCommittedPrefix+r.in.Version); err != nil {
			return fmt.Errorf("recording the point of no return: %w", err)
		}
	}
	if err := r.d.Cluster.UpdateExtensions(ctx, r.in); err != nil {
		return fmt.Errorf("updating the extensions: %w", err)
	}
	return nil
}

// visibility restores the atomic visibility modes, when the start accepted the gap.
func (r *run) visibility(ctx context.Context, env *task.Env) error {
	if !r.in.AcceptVisibilityGap {
		return task.Skip("no database was in an atomic visibility mode above off at the start")
	}
	return r.d.Cluster.RestoreVisibility(ctx)
}

// primaries restores the preferred primaries when a group failed over during the run.
func (r *run) primaries(ctx context.Context, env *task.Env) error {
	displaced, err := r.d.Cluster.PrimariesDisplaced(ctx)
	if err != nil {
		return fmt.Errorf("reading the primaries: %w", err)
	}
	if !displaced {
		return task.Skip("no group failed over during the run")
	}
	return r.d.Cluster.RestorePrimaries(ctx)
}

// finalCheck reads every server directly and then clears the state of the cluster. A check that fails ends the step with the reason and does not clear the state.
//
// When the only finding is that the leader is still rebuilding standbys (a server that was failed over during the run comes back as a standby by itself, in minutes; the
// failover hands it to the reconcile loop and does not wait for it), the check is made again every poll until the wait timeout, with the detail that says so. After the
// timeout the run pauses and names what to do. Any other finding ends the step at once.
func (r *run) finalCheck(ctx context.Context, env *task.Env) error {
	wk := waitKey("final", "check")
	since := r.waitSince(env, wk)
	if err := r.d.Cluster.FinalCheck(ctx, r.in); err != nil {
		var sr *StandbysRebuilding
		if !errors.As(err, &sr) {
			return fail(CodeCheckFailed, "the final check failed: %v", err)
		}
		if !r.d.Clock.Now().Before(since.Add(r.d.Timing.WaitTimeout)) {
			return task.Pause(fmt.Sprintf("the standbys of %s were not ready within %s (%s). The leader rebuilds them by itself: wait until GET /replication/topology shows them streaming, or start the rebuild by hand with POST /standby/rebuild on that server, then resume the run.", strings.Join(sr.Servers, ", "), r.d.Timing.WaitTimeout, sr.Detail))
		}
		return r.later(wk, since, "waiting for the standbys of "+strings.Join(sr.Servers, ", ")+" to be rebuilt by the leader (automatic, it takes minutes): "+sr.Detail)
	}
	if err := r.d.Cluster.ClearMixed(ctx); err != nil {
		return fmt.Errorf("clearing the state of the cluster: %w", err)
	}
	return nil
}

// leaderOrder keeps the order of the servers right after a failover (design section 9, "The order of the servers"): the server of the manager leader is upgraded last,
// because its install restarts the kingresd that runs the task. The step list is frozen with the order that was decided at the start, so a leader that has moved onto
// this server while others are still to be installed cannot be handled by reordering the steps. The run pauses once, says so in the pause reason, which starts with a marker that a later run finds in the detail, and goes on when
// it is resumed (the operator moves the leader, or accepts that the leader's restart happens now: the new leader takes over the run, which the design allows).
func (r *run) leaderOrder(ctx context.Context, env *task.Env, position int, s Server) error {
	leader, err := r.d.Cluster.LeaderServer(ctx)
	if err != nil {
		return fmt.Errorf("asking which server holds the manager leader: %w", err)
	}
	if leader != s.ID {
		return nil
	}
	later := false
	for j := position + 1; j < len(r.in.Servers); j++ {
		if r.in.IsImage() {
			// an image run has no install key: a server is done when its own kingresd reports the target
			h, err := r.d.Cluster.Observe(ctx, r.in.Servers[j])
			if err != nil {
				return fmt.Errorf("asking server %s for its version: %w", r.in.Servers[j].ID, err)
			}
			if !(h.Reachable && h.VersionIsTarget) {
				later = true
			}
			continue
		}
		st, err := r.d.Cluster.InstallStatus(ctx, r.in.Servers[j], RequestKey(env.Task.ID, j, r.in.Servers[j].ID))
		if err != nil {
			return fmt.Errorf("asking server %s about its install: %w", r.in.Servers[j].ID, err)
		}
		if st != InstallDone {
			later = true
		}
	}
	// The decision is in the mark of the task, not in the detail: a later pause or a message of a step replaces the detail, and a position is a number, so no id is a prefix of another.
	marker := "leader-ok:" + strconv.Itoa(position)
	if !later || env.Task.Mark == marker {
		return nil
	}
	if err := env.SetMark(ctx, marker); err != nil {
		return fmt.Errorf("recording that the leader was told about: %w", err)
	}
	return task.Pause(fmt.Sprintf("the manager leader is now on server %s, which is installed before the servers that follow it (a failover moved it after the run began). Its restart ends this run's process and a new leader takes the run over. Resume to go on, or move the leader first.", s.ID))
}
