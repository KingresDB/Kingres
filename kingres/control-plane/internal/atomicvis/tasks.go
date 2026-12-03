// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The mode task (design 4.1, 9.2): one task, kind atomicVisibility.setMode, subject atomicVisibility/<database>. Its steps depend on the stage:
//
//	off -> record       check, enter the gap (not ready, pushed, acknowledged), recording on at every group, push the expected settings, wait until recording is
//	                    continuous (Wt has passed, no prepared transaction older than the gap), mark the groups and the cluster ready
//	record -> observe   check (the cluster is ready and has been for dtx_member_retention + Wt), set the mode
//	observe -> enforce  check, dtx_window_action = rollback on EVERY node while the mode is still observe, push the expected settings, wait for a quiet window (no
//	                    overrun for Wt + dtx_window, no prepared transaction older than dtx_window), check again, set enforce
//	enforce <-> enforce the scope only: check, set
//	lower modes         the mode first, then the action back to count and the expected settings (a standby that is away is converged by the keeper)
//	-> off              the gap first (recording stops), then the mode, the action and the expected settings; the cluster stays not ready
//
// A change of the settings is never done while the mode enforces: going up the settings come first, going down the mode does, so no statement is refused by the
// settings of a moment. What does happen in that moment is that an origin whose settings hash differs from the expected one refuses to start a distributed
// transaction (design 4.1): a distributed write may fail for a few seconds and can be repeated.

type setInput struct {
	Database string `json:"database"`
	From     Mode   `json:"from"`
	To       Mode   `json:"to"`
	Scope    Scope  `json:"scope"`
	Actor    string `json:"actor"`
}

func inputOf(raw json.RawMessage) (setInput, error) {
	var in setInput
	if err := json.Unmarshal(raw, &in); err != nil || in.Database == "" || !in.To.Valid() || !in.From.Valid() || !in.Scope.Valid() {
		return in, coded("bad_input", "The input of the task is not valid.")
	}
	return in, nil
}

// Definitions returns the task definitions of this package.
func (s *Service) Definitions() []task.Definition {
	return []task.Definition{{Kind: KindSetMode, Dynamic: s.dynamic, OnFail: s.onFail}}
}

// dynamic builds the steps of a task from its input.
func (s *Service) dynamic(raw json.RawMessage) ([]task.Step, error) {
	in, err := inputOf(raw)
	if err != nil {
		return nil, err
	}
	check := task.Step{Name: "Check every node and the stage", Run: s.stepCheck}
	finish := task.Step{Name: "Record the change", Run: s.stepFinish}
	setMode := func(m Mode) task.Step {
		return task.Step{Name: "Set the mode " + string(m) + " at every shard group", Run: func(ctx context.Context, env *task.Env) error { return s.stepSetMode(ctx, env, m) }}
	}
	action := func(a Action, strict bool) task.Step {
		name := "Set dtx_window_action to " + string(a) + " on every node"
		return task.Step{Name: name, Run: func(ctx context.Context, env *task.Env) error { return s.stepSetAction(ctx, env, a, strict) }}
	}
	push := func(m Mode, a Action) task.Step {
		return task.Step{Name: "Push the expected settings to every node and wait for the acknowledgements", Run: func(ctx context.Context, env *task.Env) error { return s.stepPushExpected(ctx, env, m, a) }}
	}
	gap := func(why string) task.Step {
		return task.Step{Name: "Mark the cluster not ready and wait for every node to acknowledge", Run: func(ctx context.Context, env *task.Env) error { return s.stepGap(ctx, env, why) }}
	}
	from, to := in.From, in.To
	switch {
	case from == ModeOff && to == ModeRecord:
		return []task.Step{check, gap("recording of distributed transactions starts"), setMode(ModeRecord), push(ModeRecord, ActionCount),
			{Name: "Wait until recording is continuous, then mark the groups and the cluster ready", Run: s.stepRestore}, finish}, nil
	case from == ModeRecord && to == ModeObserve:
		return []task.Step{check, setMode(ModeObserve), finish}, nil
	case from == ModeObserve && to == ModeEnforce:
		return []task.Step{check, action(ActionRollback, true), push(ModeObserve, ActionRollback),
			{Name: "Wait for a window without a prepare overrun", Run: s.stepQuiet}, {Name: "Check again and set the mode enforce", Run: s.stepEnable}, finish}, nil
	case from == ModeEnforce && to == ModeEnforce:
		return []task.Step{check, setMode(ModeEnforce), finish}, nil
	case to == ModeOff && from.Rank() > 0:
		return []task.Step{check, gap("recording of distributed transactions stops"), setMode(ModeOff), action(ActionCount, false), push(ModeOff, ActionCount), finish}, nil
	case to.Rank() < from.Rank():
		return []task.Step{check, setMode(to), action(ActionCount, false), push(to, ActionCount), finish}, nil
	}
	return nil, coded(CodeInvalidTransition, "The change from %q to %q is not a stage change.", string(from), string(to))
}

func (s *Service) input(env *task.Env) (setInput, error) { return inputOf(env.Task.Input) }

// stepCheck repeats the check of the request, once: after it passed, a mark says so, because a run that is repeated after a later step may find the stored
// mode already moved.
func (s *Service) stepCheck(ctx context.Context, env *task.Env) error {
	in, err := s.input(env)
	if err != nil {
		return err
	}
	if _, ok := s.taskGen(ctx, env); ok {
		return nil
	}
	st, err := s.cfg.Store.Get(ctx, in.Database)
	if err != nil {
		return err
	}
	if st.Mode != in.From {
		return coded(CodeInvalidTransition, "The mode of database %q is %q, not %q as when the change was asked for.", in.Database, string(st.Mode), string(in.From))
	}
	rs, err := s.checkStage(ctx, in.Database, in.To, in.Scope)
	if err != nil {
		return err
	}
	if err := refusalOf(rs); err != nil {
		return err
	}
	return s.setTaskGen(ctx, env, st.GapGen)
}

// The mark of the task is "gen:<n>": the gap number at the time of the check, and after the gap that the task enters itself. A step that decides to restore or to
// enforce compares the stored number with it, so that a gap that a promotion entered meanwhile is not erased or overtaken (the review M5). A store that cannot
// keep marks gives no number and no comparison.
func (s *Service) setTaskGen(ctx context.Context, env *task.Env, gen int64) error {
	if err := env.SetMark(ctx, fmt.Sprintf("gen:%d", gen)); err != nil && !errors.Is(err, task.ErrNoMarks) {
		return err
	}
	return nil
}

func (s *Service) taskGen(ctx context.Context, env *task.Env) (int64, bool) {
	m, err := env.ReadMark(ctx)
	if err != nil || !strings.HasPrefix(m, "gen:") {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(m, "gen:"), 10, 64)
	return n, err == nil
}

func (s *Service) stepGap(ctx context.Context, env *task.Env, why string) error {
	in, err := s.input(env)
	if err != nil {
		return err
	}
	st, err := s.cfg.Store.Get(ctx, in.Database)
	if err != nil {
		return err
	}
	// The expected hash of the gap is that of the settings that hold until the action: the mode as it is, with the action of that mode.
	gen, err := s.enterGap(ctx, in.Database, why, in.Actor, st.Mode, actionFor(st.Mode))
	if err != nil {
		return err
	}
	return s.setTaskGen(ctx, env, gen)
}

// stepSetMode sets the mode at the primary of every group (a database setting that the write-ahead log carries to the standbys), reads it back, and stores it.
func (s *Service) stepSetMode(ctx context.Context, env *task.Env, m Mode) error {
	in, err := s.input(env)
	if err != nil {
		return err
	}
	nodes, err := s.nodes(ctx, true)
	if err != nil {
		return err
	}
	scope := ScopeAutocommit
	if m == ModeEnforce {
		scope = in.Scope
	}
	errs := s.eachNode(ctx, nodes, func(cx context.Context, n Node) error { return s.cfg.Ext.SetMode(cx, n, in.Database, m, scope) })
	if err := s.firstErr("setting the mode "+string(m), nodes, errs); err != nil {
		return err
	}
	rs, err := s.gather(ctx, in.Database)
	if err != nil {
		return err
	}
	for _, r := range primaries(rs) {
		if !r.ok() {
			return coded(CodeNodeUnreachable, "%s did not answer after the mode was set.", r.Node)
		}
		if r.St.Mode != m {
			return coded(CodeSettingsDiffer, "%s reports the mode %q after it was set to %q.", r.Node, string(r.St.Mode), string(m))
		}
	}
	return s.update(ctx, in.Database, func(d *DBState) { d.Mode, d.Scope, d.UpdatedBy = m, scope, in.Actor })
}

// update changes the stored state under the lock without raising the catalog version (a mode is not a cluster state that is pushed).
func (s *Service) update(ctx context.Context, db string, f func(d *DBState)) error {
	l := s.dbLock(db)
	l.Lock()
	defer l.Unlock()
	st, err := s.cfg.Store.Get(ctx, db)
	if err != nil {
		return err
	}
	f(&st)
	st.UpdatedAt = s.cfg.Clock.Wall().UTC()
	return s.cfg.Store.Put(ctx, st)
}

// stepSetAction sets dtx_window_action on every node. strict (the way up) fails when a node cannot be reached: enforce needs rollback on every node, a standby
// included, because one that is promoted must roll back too. Lowering is lenient for a standby: the keeper sets it when it is back.
func (s *Service) stepSetAction(ctx context.Context, env *task.Env, a Action, strict bool) error {
	nodes, err := s.nodes(ctx, false)
	if err != nil {
		return err
	}
	errs := s.eachNode(ctx, nodes, func(cx context.Context, n Node) error { return s.cfg.Ext.SetWindowAction(cx, n, a) })
	for i, e := range errs {
		if e == nil {
			continue
		}
		if strict || nodes[i].Primary {
			return s.failedOn("setting dtx_window_action to "+string(a), nodes[i], e)
		}
		s.log.Warn("atomic visibility: dtx_window_action could not be set on a standby; the keeper will", "node", nodes[i].ID, "error", e)
	}
	return nil
}

func (s *Service) stepPushExpected(ctx context.Context, env *task.Env, m Mode, a Action) error {
	in, err := s.input(env)
	if err != nil {
		return err
	}
	st, err := s.cfg.Store.Get(ctx, in.Database)
	if err != nil {
		return err
	}
	// The stored mode is what the nodes run now; the hash is computed for the mode and action of the step.
	if err := s.pushExpected(ctx, in.Database, m, a, st.Scope, in.Actor); err != nil {
		return err
	}
	if in.From == ModeOff && in.To == ModeRecord {
		// Recording is on at every primary and the state is acknowledged: the gap ends here. Wt and "prepared before the gap" count from this instant, not from
		// the moment "not ready" was stored (the review H1; the model's GapEnd is the instant recording turns on).
		if now, gerr := s.cfg.Store.Get(ctx, in.Database); gerr == nil {
			s.markGap(in.Database, now.GapGen)
		}
	}
	return nil
}

// stepRestore waits until recording is continuous and marks the groups and then the cluster ready (tryRestore).
func (s *Service) stepRestore(ctx context.Context, env *task.Env) error {
	in, err := s.input(env)
	if err != nil {
		return err
	}
	gen, ok := s.taskGen(ctx, env)
	if !ok {
		gen = -1
	}
	return s.waitRestore(ctx, in.Database, in.Actor, gen)
}

// quietReasons are the reasons that the prepare phases are not yet quiet: an overrun counted in the last Wt + dtx_window at some origin, or a kingres prepared
// transaction older than dtx_window on some primary (design 4.1, N2). The nodes must also all have the action rollback.
func (s *Service) quietReasons(set Settings, rs []reading) []Reason {
	var out []Reason
	window := set.Wt() + set.DtxWindow
	for _, r := range primaries(rs) {
		if !r.ok() {
			continue
		}
		obj := fmt.Sprintf("node %d", r.Node.ID)
		if a := r.St.LastOverrunAge; a != nil && *a < window {
			out = append(out, reason(CodeOverrunRecent, obj, "%s counted a prepare phase longer than dtx_window %s ago; the window without one must be %s.", r.Node, a.Round(time.Millisecond), window))
		}
		if a := r.St.OldestPreparedAge; a != nil && *a > set.DtxWindow {
			out = append(out, reason(CodePreparedTooOld, obj, "%s has a kingres prepared transaction %s old; none older than dtx_window (%s) may exist.", r.Node, a.Round(time.Millisecond), set.DtxWindow))
		}
	}
	for _, r := range rs {
		if r.ok() && r.St.Action != ActionRollback {
			out = append(out, reason(CodeWindowAction, fmt.Sprintf("node %d", r.Node.ID), "%s has dtx_window_action %q; enforce needs rollback on every node.", r.Node, r.St.Action))
		}
	}
	return out
}

// stepQuiet waits until quietReasons is empty, for at most QuietTimeout.
func (s *Service) stepQuiet(ctx context.Context, env *task.Env) error {
	in, err := s.input(env)
	if err != nil {
		return err
	}
	set, err := s.settings(ctx)
	if err != nil {
		return err
	}
	deadline := s.now() + s.cfg.QuietTimeout
	var last []Reason
	for {
		rs, err := s.gather(ctx, in.Database)
		if err != nil {
			return err
		}
		last = append(s.baseReasons(set, rs, false), s.quietReasons(effective(set, rs), rs)...)
		if len(last) == 0 {
			return nil
		}
		if s.now() >= deadline {
			return refusalOf(last)
		}
		if env.CancelRequested(ctx) {
			return coded("cancelled", "cancelled while waiting for a quiet window")
		}
		if err := s.cfg.Sleep(ctx, s.cfg.Poll); err != nil {
			return err
		}
	}
}

// stepEnable is the last gate before enforce (design 4.1, 9.2 2b) and the switch: the action rollback in effect on every node, no overrun in the window, no old
// prepared transaction, the cluster ready with equal settings. Any reason refuses; the task fails and the mode stays observe.
func (s *Service) stepEnable(ctx context.Context, env *task.Env) error {
	in, err := s.input(env)
	if err != nil {
		return err
	}
	set, err := s.settings(ctx)
	if err != nil {
		return err
	}
	st, err := s.cfg.Store.Get(ctx, in.Database)
	if err != nil {
		return err
	}
	rs, err := s.gather(ctx, in.Database)
	if err != nil {
		return err
	}
	if gen, ok := s.taskGen(ctx, env); ok && gen != st.GapGen {
		return coded(CodeClusterNotReady, "A gap was entered while the task ran (%s); enforce is not set.", st.GapReason)
	}
	reasons := append(s.baseReasons(set, rs, false), s.quietReasons(effective(set, rs), rs)...)
	reasons = append(reasons, s.readyReasons(set, st, rs, ActionRollback, 0)...)
	if err := refusalOf(reasons); err != nil {
		return err
	}
	return s.stepSetMode(ctx, env, ModeEnforce)
}

func (s *Service) stepFinish(ctx context.Context, env *task.Env) error {
	in, err := s.input(env)
	if err != nil {
		return err
	}
	s.audit(ctx, in.Actor, AuditModeChanged, in.Database, "success", map[string]any{"from": string(in.From), "to": string(in.To), "scope": string(in.Scope), "taskId": env.Task.ID})
	return nil
}

// onFail runs after a task failed or was cancelled. A task that stopped on the way to enforce leaves dtx_window_action at rollback while the mode is still observe;
// observe changes nothing for writers (design 9.2), so the action goes back to count. A gap that a task entered stays as it is: the keeper restores it.
func (s *Service) onFail(ctx context.Context, t task.Task) {
	in, err := inputOf(t.Input)
	if err != nil || in.From != ModeObserve || in.To != ModeEnforce {
		return
	}
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	st, err := s.cfg.Store.Get(c, in.Database)
	if err != nil || st.Mode != ModeObserve {
		return
	}
	// A node that runs enforce because the switch reached it before it failed is put back to the stored mode first; the action is lowered only when no node is
	// left in enforce (the review M1: never enforce with the action count).
	rs, err := s.gather(c, in.Database)
	if err != nil {
		return
	}
	for _, r := range primaries(rs) {
		if r.ok() && r.St.Mode != st.Mode {
			if err := s.cfg.Ext.SetMode(c, r.Node, in.Database, st.Mode, st.Scope); err != nil {
				s.log.Warn("atomic visibility: a node could not be put back to the stored mode; the action stays rollback and the keeper repeats it", "node", r.Node.ID, "error", err)
				return
			}
		}
	}
	nodes, err := s.nodes(c, false)
	if err != nil {
		return
	}
	errs := s.eachNode(c, nodes, func(cx context.Context, n Node) error { return s.cfg.Ext.SetWindowAction(cx, n, ActionCount) })
	for i, e := range errs {
		if e != nil {
			s.log.Warn("atomic visibility: dtx_window_action could not be put back to count", "node", nodes[i].ID, "error", e)
		}
	}
	if err := s.pushExpected(c, in.Database, ModeObserve, ActionCount, st.Scope, in.Actor); err != nil {
		s.log.Warn("atomic visibility: the expected settings could not be pushed after a failed switch", "database", in.Database, "error", err)
	}
}
