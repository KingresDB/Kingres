// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The task wal.move (phase 20, design sections 9 and 17): the WAL of the instances of one server is moved, one instance at a time, into the WAL root.
// The leader decides and checks; the files and the stops are the server's (internal/walserver, the call POST /wal/move). The subject of the task is of
// its own type, walmove/<serverId>, so that it holds no failover of its server (a failover has the subject server/<id>).
//
// No step tests the switches: once submitted, switching Warm-up or the part off neither cancels nor pauses the move (a move that has stopped its
// instance must end, not wait).

// KindWalMove is the task kind.
const KindWalMove = "wal.move"

// WalRemote is the WAL root of a server: asked directly on this server, over the internal API on another one.
type WalRemote interface {
	WalCheck(ctx context.Context, server string, req wire.WalCheckRequest) (wire.WalCheckResponse, error)
	WalPrepare(ctx context.Context, server string, req wire.WalPrepareRequest) (wire.WalPrepareResponse, error)
	WalMove(ctx context.Context, server string, req wire.WalMoveRequest) (wire.WalMoveResponse, error)
	// WalState is WalMove for the phases inspect and status when no task run makes the call (the reads of the console and of the alerts): a call of a
	// task carries the fence header of its run, a read has none.
	WalState(ctx context.Context, server string, req wire.WalMoveRequest) (wire.WalMoveResponse, error)
}

// MoveWalRequest is the body of moveWalDirectory.
type MoveWalRequest struct {
	Directory                string `json:"directory"`
	AcknowledgeDowntime      bool   `json:"acknowledgeDowntime"`
	AcknowledgePrimaryOutage bool   `json:"acknowledgePrimaryOutage"`
}

type walMoveInstance struct {
	ID    int    `json:"id"`
	Port  int    `json:"port"`
	Role  string `json:"role"`
	Group int    `json:"group"`
	// Outage says that the stop of this instance is an outage of its group (a primary without a ready standby).
	Outage bool `json:"outage,omitempty"`
}

type walMoveInput struct {
	ServerID        string            `json:"serverId"`
	Actor           string            `json:"actor"`
	Directory       string            `json:"directory"`
	ClusterID       string            `json:"clusterId"`
	NeededBytes     int64             `json:"neededBytes"`
	AckOutage       bool              `json:"acknowledgePrimaryOutage,omitempty"`
	StopWaitMinutes int               `json:"stopWaitMinutes"`
	OrphanMinutes   int               `json:"orphanMinutes"`
	Instances       []walMoveInstance `json:"instances"`
}

// The marks of the task: a mark with this prefix says that the stop of an instance has been requested, so the task is committed: it is paused, never
// failed or canceled, until the instance is on a safe directory.
const (
	walMarkCommitted = "committed:"
	walMarkIdle      = "idle"
)

// Task codes of a move (Task.error.code or a warning; not problem codes).
const (
	CodeWalMoveRolledBack = "wal_move_rolled_back"
	CodeWalMoveSlotRisk   = "wal_move_slot_risk"
)

type walMoveError struct{ code, msg string }

func (e *walMoveError) Error() string       { return e.msg }
func (e *walMoveError) TaskCode() string    { return e.code }
func (e *walMoveError) TaskRetryable() bool { return false }
func walFail(code, format string, a ...any) error {
	return &walMoveError{code: code, msg: fmt.Sprintf(format, a...)}
}

func (o *Ops) walRemote() (WalRemote, error) {
	if o.Wal == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server cannot reach the WAL directory of a server.")
	}
	return o.Wal, nil
}

// clusterID reads the id of the cluster from the system database.
func (o *Ops) clusterID(ctx context.Context) (string, error) {
	var id string
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var v []byte
		if err := tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = 'cluster.id'`).Scan(&v); err != nil {
			return err
		}
		return json.Unmarshal(v, &id)
	})
	if err != nil || id == "" {
		return "", problem.New(problem.ServiceUnavailable, "The id of the cluster cannot be read now.").WithRetryAfter(5)
	}
	return id, nil
}

// SumWalAllowances composes the terms of the features that keep WAL into the one reader that Ops.WalAllowance is: each term is read at the moment of the check and the
// terms are added through walcheck.SumAllowances. The phases of 0.4.0 add their term to the list given here (backup in kingresd; live transfer joins in the same call).
func SumWalAllowances(terms ...func(ctx context.Context) walcheck.AllowanceFunc) func(ctx context.Context) walcheck.AllowanceFunc {
	return func(ctx context.Context) walcheck.AllowanceFunc {
		fs := make([]walcheck.AllowanceFunc, 0, len(terms))
		for _, t := range terms {
			if t != nil {
				fs = append(fs, t(ctx))
			}
		}
		return walcheck.SumAllowances(fs...)
	}
}

// WalAllowanceFunc is the allowance of other features for the size checks of the WAL device now (nil when none is set or none applies).
func (o *Ops) WalAllowanceFunc(ctx context.Context) walcheck.AllowanceFunc {
	if o == nil || o.WalAllowance == nil {
		return nil
	}
	return o.WalAllowance(ctx)
}

// walNeed is the size the WAL device of the server needs: the sum over its instances of max_wal_size, wal_keep_size and the slot retention of the
// standbys of the group, plus the margin and the allowance of other features. The settings in force are not read per instance in this release: the
// defaults of PostgreSQL are taken (max_wal_size 1 GiB, wal_keep_size 0), which is what the console writes unless the administrator changed them.
func walNeed(in []walMoveInstance, hasStandby map[int]bool, allowance walcheck.AllowanceFunc) int64 {
	need := make([]walcheck.InstanceNeed, 0, len(in))
	for _, i := range in {
		n := walcheck.InstanceNeed{MaxWalSizeBytes: 1 << 30}
		if i.Role == "primary" && hasStandby[i.Group] {
			n.Standbys = 1
		}
		need = append(need, n)
	}
	return walcheck.NeedBytes(need, config.DefaultHA().SlotLimitBytes, allowance)
}

// WalAllowanceBytes is the term of the live transfer (phase 24, R8) in the size of the WAL device of one server: the slots that active transfers hold on
// the instances of the server that keep their WAL below the root, times liveTransfer.maxRetainedWalBytes. The size check of a WAL move, the warning of the
// Configuration push and the disk alert all add it; the setup does not (a cluster that is being made has no transfer). An error means that the figure was
// not read, and the caller then neither raises nor clears what it reports.
func (o *Ops) WalAllowanceBytes(ctx context.Context, server string) (int64, error) {
	remote, err := o.walRemote()
	if err != nil {
		return 0, err
	}
	list, listed, err := o.serverPreloadInstances(ctx, server)
	if err != nil || !listed {
		return 0, fmt.Errorf("the instances of the server cannot be read")
	}
	var in []walMoveInstance
	for _, p := range list {
		r, err := remote.WalState(ctx, server, wire.WalMoveRequest{Phase: wire.WalMoveInspect, InstanceID: p.ID})
		if err != nil || r.Marker == "" {
			continue // this instance keeps its WAL in its data directory
		}
		in = append(in, walMoveInstance{ID: p.ID})
	}
	if len(in) == 0 {
		return 0, nil
	}
	f, err := o.liveWalAllowance(ctx, in)
	if err != nil {
		return 0, err
	}
	var sum int64
	for i := range in {
		sum += f(i)
	}
	return sum, nil
}

// liveWalAllowance is the term of the live transfer (phase 24, R8) for the instances in the order of in: the slots that active transfers hold on each
// instance times liveTransfer.maxRetainedWalBytes. A read that fails is an error and not a zero: the size check must not pass on a figure it did not read.
func (o *Ops) liveWalAllowance(ctx context.Context, in []walMoveInstance) (walcheck.AllowanceFunc, error) {
	var slots map[int]int
	var set api.LiveTransferSettings
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var err error
		if set, err = livetransfer.Load(ctx, tx); err != nil {
			return err
		}
		slots, err = livetransfer.Records{Run: func(_ context.Context, f func(pgx.Tx) error) error { return f(tx) }}.SlotsPerNode(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	nodes := make([]int, len(in))
	for i, w := range in {
		nodes[i] = w.ID
	}
	return livetransfer.WALAllowance(set.MaxRetainedWalBytes, nodes, slots), nil
}

// planWalMove reads the instances of the server and applies the refusals of the design that the roles decide. The same function is the step Check the
// plan, because roles change between the request and the run.
func (o *Ops) planWalMove(ctx context.Context, server string, ackOutage bool) ([]walMoveInstance, int64, error) {
	list, ok, err := o.serverPreloadInstances(ctx, server)
	if err != nil {
		return nil, 0, problem.New(problem.ServiceUnavailable, "The instances of the server cannot be read now.").WithRetryAfter(5)
	}
	if !ok || len(list) == 0 {
		return nil, 0, problem.New(problem.UnsupportedOp, "The server has no instance.")
	}
	topo, err := o.topology().Instances(ctx)
	if err != nil {
		return nil, 0, problem.New(problem.ServiceUnavailable, "The roles of the instances cannot be read now.").WithRetryAfter(5)
	}
	hasStandby := map[int]bool{}
	for _, t := range topo {
		if t.Role == "primary" && t.HasStandby {
			hasStandby[t.Group] = true
		}
	}
	var out []walMoveInstance
	for _, p := range list {
		if p.Copying {
			return nil, 0, problem.New(problem.OperationInProgress, fmt.Sprintf("Instance %d of the server is being copied; move the WAL when it streams.", p.ID))
		}
		wi := walMoveInstance{ID: p.ID, Port: p.Port, Role: p.Role, Group: p.Group}
		if p.Role == "primary" {
			switch {
			case p.Group == 0:
				return nil, 0, problem.New(problem.WalMoveSystemDatabase, fmt.Sprintf("Instance %d holds the system database of the control plane (the primary of the map group). It is never moved in place: hand the role over first (a switchover of the map group); a cluster of one server, or one whose map group has no standby, cannot move that WAL and gets a separate WAL only at the setup.", p.ID))
			case hasStandby[p.Group]:
				return nil, 0, problem.New(problem.WalMoveSwitchoverRequired, fmt.Sprintf("Instance %d is the primary of group %d, which has a ready standby: switch the group over first (POST /servers/{id}/failover) and start the move when it has completed.", p.ID, p.Group))
			default:
				if !ackOutage {
					return nil, 0, problem.Validation("The request is invalid.", problem.FieldError{Field: "/acknowledgePrimaryOutage", Message: fmt.Sprintf("instance %d is the primary of group %d, which has no ready standby: its stop is an outage of the group; set acknowledgePrimaryOutage", p.ID, p.Group), Code: "required"})
				}
				wi.Outage = true
			}
		}
		out = append(out, wi)
	}
	// The order: standby instances first, then the own instance of the server, then a promoted standby (a primary of another group).
	rank := func(i walMoveInstance) int {
		switch {
		case i.Role == "standby":
			return 0
		case i.ID == 1:
			return 1
		}
		return 2
	}
	sort.SliceStable(out, func(a, b int) bool {
		if ra, rb := rank(out[a]), rank(out[b]); ra != rb {
			return ra < rb
		}
		return out[a].ID < out[b].ID
	})
	live, err := o.liveWalAllowance(ctx, out)
	if err != nil {
		return nil, 0, problem.New(problem.ServiceUnavailable, "The WAL that the live transfers may hold cannot be read now.").WithRetryAfter(5)
	}
	// The terms of the other features (backup, read through Ops.WalAllowance) and the term of the live transfers (which needs the instances, so it is read here) are added.
	return out, walNeed(out, hasStandby, walcheck.SumAllowances(o.WalAllowanceFunc(ctx), live)), nil
}

// PrepareWalMove reads the switches, checks the root on the server and the roles, and returns the task input; it is the whole of the refusals of the
// request.
func (o *Ops) PrepareWalMove(ctx context.Context, actor, server string, req MoveWalRequest) (walMoveInput, error) {
	core := o.Warmup()
	s, err := core.Reader.Require(ctx, warmup.PartWalMove)
	if err != nil {
		return walMoveInput{}, err
	}
	if !req.AcknowledgeDowntime {
		return walMoveInput{}, problem.Validation("The request is invalid.", problem.FieldError{Field: "/acknowledgeDowntime", Message: "must be true: the instances of the server are stopped one at a time and their group has no synchronous copy meanwhile", Code: "required"})
	}
	if req.Directory != walcheck.Root {
		return walMoveInput{}, problem.New(problem.WalDirectoryUnusable, "Only "+walcheck.Root+" is accepted. Mount the device there.").WithReasons([]wire.WalReason{{Code: walcheck.OutsideWalRoot, Text: "Only " + walcheck.Root + " is accepted."}})
	}
	remote, err := o.walRemote()
	if err != nil {
		return walMoveInput{}, err
	}
	insts, need, err := o.planWalMove(ctx, server, req.AcknowledgePrimaryOutage)
	if err != nil {
		return walMoveInput{}, err
	}
	cid, err := o.clusterID(ctx)
	if err != nil {
		return walMoveInput{}, err
	}
	chk, err := remote.WalCheck(ctx, server, wire.WalCheckRequest{Directory: req.Directory, NeededBytes: need, ClusterID: cid, ServerID: server})
	if err != nil {
		return walMoveInput{}, problem.New(problem.ServiceUnavailable, "The WAL directory of the server cannot be checked now.").WithRetryAfter(5)
	}
	if !chk.OK {
		msg := "The WAL directory cannot be used."
		if len(chk.Reasons) > 0 {
			msg = chk.Reasons[0].Text
		}
		return walMoveInput{}, problem.New(problem.WalDirectoryUnusable, msg).WithReasons(chk.Reasons)
	}
	return walMoveInput{ServerID: server, Actor: actor, Directory: req.Directory, ClusterID: cid, NeededBytes: need,
		StopWaitMinutes: s.WalMove.StopWaitMinutes, OrphanMinutes: s.WalMove.OrphanMinutes, Instances: insts, AckOutage: req.AcknowledgePrimaryOutage}, nil
}

// MoveWalDirectory is moveWalDirectory: it starts the task wal.move.
func (o *Ops) MoveWalDirectory(ctx context.Context, actor, server string, req MoveWalRequest) (task.Task, error) {
	in, err := o.PrepareWalMove(ctx, actor, server, req)
	if err != nil {
		return task.Task{}, err
	}
	// Held: the task runs in a goroutine of the phase, never through the poll loop, which would pause it (design section 9, point 1).
	return o.StartTaskHeld(ctx, KindWalMove, "walmove", server, in, actor)
}

const (
	stepWalPlan = "Check the plan"
	stepWalInst = "Move the WAL of instance %d"
)

func (o *Ops) walMoveDefinitions() []task.Definition {
	return []task.Definition{{
		Kind: KindWalMove,
		Dynamic: func(raw json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[walMoveInput](raw)
			if err != nil {
				return nil, err
			}
			steps := []task.Step{{Name: stepWalPlan, Run: o.stepWalPlan}}
			for _, in := range p.Instances {
				steps = append(steps, task.Step{Name: fmt.Sprintf(stepWalInst, in.ID), Run: func(ctx context.Context, env *task.Env) error {
					return o.stepWalInstance(ctx, env, in)
				}})
			}
			return steps, nil
		},
		// Once the stop of an instance has been requested the task is paused, never failed or canceled, until the instance is on a safe directory.
		Committed: walMoveCommittedNote,
		CanceledNote: func(_ context.Context, _ task.Task) string {
			return "The server did not come back; nothing was undone from the leader; the server's local recovery brings its instance to a safe state if it returns."
		},
		Cancellable: func(t task.Task) bool { return t.State != task.Done && t.State != task.Failed },
	}}
}

func walMoveCommittedNote(t task.Task) (string, bool) {
	if strings.HasPrefix(t.Mark, walMarkCommitted) || t.Mark == task.MarkUnreadable {
		return "The WAL of an instance is being moved: the instance has been stopped. The server brings it to a safe state by itself; resume the task or cancel it when the server is gone.", true
	}
	return "", false
}

// stepWalPlan is the step Check the plan: the roles and the root once more, and the preparation of the root (the root marker) on the server.
func (o *Ops) stepWalPlan(ctx context.Context, env *task.Env) error {
	p, err := inputOf[walMoveInput](env.Task)
	if err != nil {
		return err
	}
	remote, err := o.walRemote()
	if err != nil {
		return err
	}
	if !isDetached(ctx) {
		return walPause(walPauseClaimed, "taken over by the task engine's poll loop; it is resumed by itself")
	}
	list, need, err := o.planWalMove(ctx, p.ServerID, p.AckOutage)
	if err != nil {
		return err
	}
	prep, err := remote.WalPrepare(ctx, p.ServerID, wire.WalPrepareRequest{Directory: p.Directory, ClusterID: p.ClusterID, ServerID: p.ServerID, NeededBytes: need})
	if err != nil {
		return fmt.Errorf("preparing the WAL directory of server %s: %w", p.ServerID, err)
	}
	if !prep.OK {
		msg := "the WAL directory cannot be used"
		if len(prep.Reasons) > 0 {
			msg = prep.Reasons[0].Code + ": " + prep.Reasons[0].Text
		}
		return fmt.Errorf("server %s: %s", p.ServerID, msg)
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("The WAL directory of server %s is ready (%s, %s).", p.ServerID, prep.MountSource, prep.FilesystemType))
	// The slot rule of M29, before any stop.
	return o.checkSlotRisk(ctx, env, remote, p.ServerID, list)
}

// stepWalInstance moves the WAL of one instance: prepare, run, and then poll the server every two seconds until the state says what happened.
func (o *Ops) stepWalInstance(ctx context.Context, env *task.Env, in walMoveInstance) error {
	p, err := inputOf[walMoveInput](env.Task)
	if err != nil {
		return err
	}
	remote, err := o.walRemote()
	if err != nil {
		return err
	}
	if !isDetached(ctx) {
		// The poll loop of the engine claimed the task: the step is long, so it does the short thing. The term hook resumes it (ResumeWalMoves).
		return walPause(walPauseClaimed, "taken over by the task engine's poll loop; it is resumed by itself")
	}
	req := wire.WalMoveRequest{InstanceID: in.ID, TaskID: env.Task.ID, Directory: p.Directory, ClusterID: p.ClusterID, ServerID: p.ServerID,
		StopWaitMinutes: p.StopWaitMinutes, OrphanMinutes: p.OrphanMinutes}
	call := func(phase wire.WalMovePhase) (wire.WalMoveResponse, error) {
		r := req
		r.Phase = phase
		return remote.WalMove(ctx, p.ServerID, r)
	}
	// The preparation is idempotent: a step that runs again after a change of leader finds the move of this task as it was, and an instance that is already
	// below the root is skipped.
	pr, err := call(wire.WalMovePrepare)
	if err != nil {
		return walStepError(p.ServerID, in.ID, err)
	}
	if pr.Ended == "alreadyBelowRoot" {
		_ = env.SetDetail(ctx, fmt.Sprintf("Instance %d already has its WAL below the root.", in.ID))
		return nil
	}
	// From here the stop may be requested: the task is committed.
	if !strings.HasPrefix(env.Task.Mark, walMarkCommitted) {
		if err := env.SetMark(ctx, fmt.Sprintf("%s%d", walMarkCommitted, in.ID)); err != nil {
			return err
		}
	}
	// A standby of a group leaves the synchronous set before its stop (T-W5); the release lapses by itself if nobody renews or ends it.
	var syn *walSyncOf
	if s, ok := o.syncOf(ctx, p.ServerID, in); ok {
		syn = s
		ttl := time.Duration(p.StopWaitMinutes+p.OrphanMinutes+5) * time.Minute
		if o.walOrphanUnit > 0 {
			ttl = time.Duration(p.StopWaitMinutes+p.OrphanMinutes+5) * o.walOrphanUnit
		}
		syn.release(ctx, env, ttl)
	}
	end := func() { // the standby goes back under the rule of the agent on every end that leaves the instance running or restored
		if syn != nil {
			syn.restore(ctx)
		}
	}
	if _, err := call(wire.WalMoveRun); err != nil {
		end()
		return walStepError(p.ServerID, in.ID, err)
	}
	unit := o.walOrphanUnit
	if unit <= 0 {
		unit = time.Minute
	}
	orphan := time.Duration(p.OrphanMinutes) * unit
	if orphan <= 0 {
		orphan = 10 * unit
	}
	var silentSince time.Time
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(o.walPoll()):
		}
		r, err := call(wire.WalMoveStatus)
		if err != nil {
			if silentSince.IsZero() {
				silentSince = time.Now()
			}
			if time.Since(silentSince) >= orphan {
				return walPause(walPauseUnreachable, "")
			}
			continue
		}
		silentSince = time.Time{}
		// The slot of a stopped standby holds WAL back on its primary: before the point of no return the move is rolled back when it passes three
		// quarters of the limit, and the standby is started to catch up (the agent would otherwise drop the slot and rebuild the standby).
		if syn != nil && !r.Passed && r.State == "running" {
			if held, limit, over := syn.slotPassed(ctx); over {
				if rb, err := call(wire.WalMoveRollback); err == nil && rb.State != "failed" {
					_ = env.SetMark(ctx, walMarkIdle)
					end()
					return walFail(CodeWalMoveRolledBack, "The move of the WAL of instance %d was rolled back because the slot of the standby holds %d bytes of the WAL of its primary, more than three quarters of %d, the limit at which the slot is dropped: the instance runs on its own directory and catches up.", in.ID, held, limit)
				}
			}
		}
		switch {
		case r.State == "ended" && r.Ended == "rolledBackLocally":
			_ = env.SetMark(ctx, walMarkIdle)
			end()
			return walFail(CodeWalMoveRolledBack, "The move of the WAL of instance %d was rolled back by the server: the instance runs on its own directory.", in.ID)
		case r.State == "ended":
			return o.walMoveDone(ctx, env, in, syn)
		case r.State == "idle" && r.Phase == "done":
			return o.walMoveDone(ctx, env, in, syn)
		case r.State == "idle":
			if _, err := call(wire.WalMoveRun); err != nil { // the goroutine of the server is gone (its state file says where it was): go on from there
				return walStepError(p.ServerID, in.ID, err)
			}
		case r.State == "paused":
			// stopWaitExceeded or startedWithWarning: the state stays on the server and an operator resumes or cancels. The release stays until it lapses.
			text := ""
			if r.Pause == walPauseWarning {
				text = r.Warning
			}
			return walPause(r.Pause, text)
		case r.State == "failed":
			if r.Passed {
				return walPause(walPauseWarning, r.Detail)
			}
			if rb, err := call(wire.WalMoveRollback); err == nil && rb.State != "failed" {
				_ = env.SetMark(ctx, walMarkIdle)
				end()
				return walFail(CodeWalMoveRolledBack, "The move of the WAL of instance %d failed (%s) and was rolled back: the instance runs on its own directory.", in.ID, r.Detail)
			}
			return task.Pause("rollbackNeedsAnOperator")
		}
	}
}

func (o *Ops) walMoveDone(ctx context.Context, env *task.Env, in walMoveInstance, syn *walSyncOf) error {
	if err := env.SetMark(ctx, walMarkIdle); err != nil {
		return err
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("The WAL of instance %d is below the root.", in.ID))
	if syn == nil {
		return nil
	}
	// The standby is given back to the rule of the agent and the move waits until the primary names it again; a standby that does not come back is a
	// warning on the task (the pause startedWithWarning, nothing is undone).
	syn.restore(ctx)
	if w := syn.waitBack(ctx); w != "" {
		return walPause(walPauseWarning, w)
	}
	return nil
}

func (o *Ops) walPoll() time.Duration {
	if o.WalPollInterval > 0 {
		return o.WalPollInterval
	}
	return 2 * time.Second
}

func walStepError(server string, id int, err error) error {
	var ae *peerclient.APIError
	if errors.As(err, &ae) {
		return fmt.Errorf("server %s, instance %d: %s: %s", server, id, ae.Code, ae.Message)
	}
	return fmt.Errorf("server %s, instance %d: %w", server, id, err)
}

// Compile-time use of the instance package for the guard error (the REST layer maps it to wal_move_in_progress).
var _ = instance.ErrWalMoveInProgress

// WalDirectoryInstance is one instance of the answer of getWalDirectory.
type WalDirectoryInstance struct {
	InstanceID int     `json:"instanceId"`
	WalPath    string  `json:"walPath"`
	WalBytes   *int64  `json:"walBytes"`
	LinkTarget *string `json:"linkTarget"`
	Marker     *string `json:"marker"`
}

// WalDirectoryMove is the unfinished move of a server.
type WalDirectoryMove struct {
	TaskID                int64  `json:"taskId"`
	Phase                 string `json:"phase"`
	InstanceID            *int   `json:"instanceId"`
	State                 string `json:"state"`
	PointOfNoReturnPassed bool   `json:"pointOfNoReturnPassed"`
}

// WalDirectoryState is the answer of getWalDirectory (contract 0.41.0).
type WalDirectoryState struct {
	ServerID       string                 `json:"serverId"`
	WalRoot        string                 `json:"walRoot"`
	Mounted        bool                   `json:"mounted"`
	MountSource    *string                `json:"mountSource"`
	FilesystemType *string                `json:"filesystemType"`
	Owner          *string                `json:"owner"`
	Instances      []WalDirectoryInstance `json:"instances"`
	FreeBytes      *int64                 `json:"freeBytes"`
	NeededBytes    *int64                 `json:"neededBytes"`
	SameDevice     *bool                  `json:"sameDeviceAsData"`
	Move           *WalDirectoryMove      `json:"move"`
}

// GetWalDirectory is getWalDirectory: file metadata of one server and the state of an unfinished move; it opens no session and works while the feature
// is off.
func (o *Ops) GetWalDirectory(ctx context.Context, server string) (WalDirectoryState, error) {
	remote, err := o.walRemote()
	if err != nil {
		return WalDirectoryState{}, err
	}
	out := WalDirectoryState{ServerID: server, WalRoot: walcheck.Root, Instances: []WalDirectoryInstance{}}
	// A server that does not answer is a state of that server, not a fault of this call: the answer is quick and says so (409, no Retry-After), because a client that is told
	// to try again in 5 seconds does so for as long as the page is open (C09: four and more polls against a dead server).
	uctx, stop := context.WithTimeout(ctx, walUnreachableAfter)
	defer stop()
	unreachable := problem.New(problem.ServerUnreachable, "Server "+server+" does not answer, so its WAL directory cannot be read. Nothing is known about the directory until the server is back.")
	list, ok, err := o.serverPreloadInstances(uctx, server)
	if err != nil || !ok {
		if uctx.Err() != nil || (err != nil && server != o.ServerHost) {
			return out, unreachable
		}
		return out, problem.New(problem.ServiceUnavailable, "The server cannot be read now.").WithRetryAfter(5)
	}
	cid, _ := o.clusterID(ctx)
	chk, err := remote.WalCheck(uctx, server, wire.WalCheckRequest{Directory: walcheck.Root, ClusterID: cid, ServerID: server})
	if err != nil {
		if uctx.Err() != nil || server != o.ServerHost {
			return out, unreachable
		}
		return out, problem.New(problem.ServiceUnavailable, "The server cannot be read now.").WithRetryAfter(5)
	}
	out.Mounted = chk.Mounted
	if chk.MountSource != "" {
		out.MountSource = &chk.MountSource
	}
	if chk.FilesystemType != "" {
		out.FilesystemType = &chk.FilesystemType
	}
	if chk.Mounted {
		out.FreeBytes, out.SameDevice = &chk.FreeBytes, &chk.SameDevice
	}
	var move *WalDirectoryMove
	for _, p := range list {
		r, err := remote.WalState(ctx, server, wire.WalMoveRequest{Phase: wire.WalMoveInspect, InstanceID: p.ID})
		if err != nil {
			continue
		}
		in := WalDirectoryInstance{InstanceID: p.ID, WalPath: r.WalPath, WalBytes: r.WalBytes}
		if r.LinkTarget != "" {
			in.LinkTarget = &r.LinkTarget
		}
		if r.Marker != "" {
			in.Marker = &r.Marker
		}
		out.Instances = append(out.Instances, in)
		if st, err := remote.WalState(ctx, server, wire.WalMoveRequest{Phase: wire.WalMoveStatus, InstanceID: p.ID}); err == nil && st.Phase != "done" && st.Phase != "" && st.Phase != "inspect" && move == nil {
			id := p.ID
			move = &WalDirectoryMove{Phase: st.Phase, InstanceID: &id, State: st.State, PointOfNoReturnPassed: st.Passed}
		}
	}
	// The task of an unfinished move of this server.
	_ = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var id int64
		var state string
		err := tx.QueryRow(ctx, `SELECT id, state FROM kingres_cp.task WHERE kind = 'wal.move' AND subject_id = $1 AND state IN ('pending', 'running', 'paused') ORDER BY id DESC LIMIT 1`, server).Scan(&id, &state)
		if err != nil {
			return nil
		}
		if move == nil {
			move = &WalDirectoryMove{State: state, Phase: "prepared"}
		}
		move.TaskID = id
		return nil
	})
	out.Move = move
	return out, nil
}

// WalDeviceFacts reads the WAL device of a server for the warning of the Configuration push: the bytes free on it, how many instances keep their WAL below
// the root, and how many of those are the primary of a group that has a standby. ok is false for a server whose instances keep no WAL there (and for a
// server that cannot be read), so that it neither raises nor clears the warning.
func (o *Ops) WalDeviceFacts(ctx context.Context, server string) (free int64, instances, standbys int, ok bool) {
	remote, err := o.walRemote()
	if err != nil {
		return 0, 0, 0, false
	}
	list, listed, err := o.serverPreloadInstances(ctx, server)
	if err != nil || !listed {
		return 0, 0, 0, false
	}
	chk, err := remote.WalCheck(ctx, server, wire.WalCheckRequest{Directory: walcheck.Root})
	if err != nil || !chk.Mounted {
		return 0, 0, 0, false
	}
	hasStandby := map[int]bool{}
	if topo, err := o.topology().Instances(ctx); err == nil {
		for _, t := range topo {
			if t.Role == "primary" && t.HasStandby {
				hasStandby[t.Group] = true
			}
		}
	}
	for _, p := range list {
		r, err := remote.WalState(ctx, server, wire.WalMoveRequest{Phase: wire.WalMoveInspect, InstanceID: p.ID})
		if err != nil || r.Marker == "" {
			continue // this instance keeps its WAL in its data directory
		}
		instances++
		if p.Role == "primary" && hasStandby[p.Group] {
			standbys++
		}
	}
	return chk.FreeBytes, instances, standbys, instances > 0
}

// walUnreachableAfter is how long a read of the WAL directory of another server waits for it before it says that the server does not answer.
const walUnreachableAfter = 4 * time.Second
