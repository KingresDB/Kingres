// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdccutover is the part of the cutover of phase 25 (a running mirror turned into a finished migration, design section 6 and rule C20) that needs no stream
// and no connection: the state machine and what each request means in each state, the readiness check, the proof of the level, the arithmetic of the sequences with
// their margin, the classification of the foreign keys, the plan and its digest, and the read-only catalog queries of every source kind.
//
// Nothing here writes to a source. The queries are text for the observer to run; the package never opens a connection.
package cdccutover

import (
	"errors"
	"fmt"
)

// State is the state of a mirror (design section 6, "States").
type State string

// The states of a mirror.
const (
	Draft        State = "draft"
	Preflight    State = "preflight"
	Ready        State = "ready"
	Preparing    State = "preparing"
	Snapshotting State = "snapshotting"
	Streaming    State = "streaming"
	Degraded     State = "degraded"
	Paused       State = "paused"
	Stopping     State = "stopping"
	Stopped      State = "stopped"
	Cutover      State = "cutover"
	Finishing    State = "finishing"
	Finished     State = "finished"
	Broken       State = "broken"
	Failed       State = "failed"
)

// AllStates lists every state.
var AllStates = []State{Draft, Preflight, Ready, Preparing, Snapshotting, Streaming, Degraded, Paused, Stopping, Stopped, Cutover, Finishing, Finished, Broken, Failed}

// Active reports whether a mirror in the state counts as active for rule C1: every state but draft, ready, stopped, finished and failed (preflight is a check that
// holds no connection of the mirror and is not active either; paused, broken, cutover and finishing are).
func (s State) Active() bool {
	switch s {
	case Draft, Preflight, Ready, Stopped, Finished, Failed:
		return false
	}
	return true
}

// Event is something that moves a mirror from a state of the cutover to another. Only the three requests of an administrator and the engine's own steps of a task the
// administrator started are events; no keeper pass takes an edge of the cutover (rule C20, phase 24's R7).
type Event string

// The events of the cutover.
const (
	// EvCutover is cutoverCdcMirror (the confirmation text and the plan's digest).
	EvCutover Event = "cutover"
	// EvCancel is cancelCdcCutover.
	EvCancel Event = "cancel"
	// EvCommitted is the engine's recording of Committed at the start of step 3 of cdc.finish (the point of no return), after finishCdcMirror.
	EvCommitted Event = "committed"
	// EvFinished is the end of cdc.finish.
	EvFinished Event = "finished"
	// EvLost is a position lost, a source regressed or changed during the wait: the mirror is broken.
	EvLost Event = "lost"
)

// Error codes of the cutover (the `code` of a 409 or 422 answer).
const (
	CodeNotReady     = "cutover_not_ready"
	CodeNotLevel     = "cutover_not_level"
	CodeCutoverOpen  = "cutover_open"
	CodeFinishCommit = "finish_committed"
	CodeVerifyFailed = "verification_failed"
	CodeBadEdge      = "invalid_state"
)

// Error is an error with the code a REST answer carries.
type Error struct {
	Code   string
	Detail string
}

func (e *Error) Error() string {
	if e.Detail == "" {
		return e.Code
	}
	return e.Code + ": " + e.Detail
}

// CodeOf returns the code of err, or "" when it is not an *Error.
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

type edge struct {
	from State
	ev   Event
}

var edges = map[edge]State{
	{Streaming, EvCutover}:  Cutover,
	{Cutover, EvCancel}:     Streaming,
	{Cutover, EvCommitted}:  Finishing,
	{Finishing, EvFinished}: Finished,
	// a position lost or a source that changed ends the wait
	{Cutover, EvLost}:   Broken,
	{Finishing, EvLost}: Broken,
}

// Next returns the state after an event, or an error naming why the edge does not exist. A cancel after Committed is finish_committed.
func Next(s State, ev Event) (State, error) {
	if to, ok := edges[edge{s, ev}]; ok {
		return to, nil
	}
	switch {
	case ev == EvCancel && s == Finishing:
		return s, &Error{CodeFinishCommit, "the point of no return was recorded"}
	case ev == EvCutover && s == Cutover:
		return s, &Error{CodeCutoverOpen, "a cutover is already open"}
	}
	return s, &Error{CodeBadEdge, fmt.Sprintf("no edge from %s on %s", s, ev)}
}

// Request is a request of an administrator against a mirror, as the cutover section 6 (i) lists the ones that meet an open cutover.
type Request string

// The requests that the cutover rules constrain.
const (
	ReqRead       Request = "read"
	ReqPause      Request = "pauseCdcMirror"
	ReqStop       Request = "stopCdcMirror"
	ReqResnapshot Request = "resnapshotCdcMirror"
	ReqUpdate     Request = "updateCdcMirror"
	ReqDelete     Request = "deleteCdcMirror"
	ReqSettings   Request = "updateCdcMirrorSettings"
	ReqPlan       Request = "planCdcCutover"
	ReqCutover    Request = "cutoverCdcMirror"
	ReqFinish     Request = "finishCdcMirror"
	ReqCancel     Request = "cancelCdcCutover"
	ReqStopAll    Request = "stop --all"
)

// Allowed answers whether a request may run against a mirror in the state, in the terms of section 6 (i): from cutover the listed requests answer 409 cutover_open,
// from finishing everything but a read answers 409 finish_committed (stop --all skips the mirror with a message), and a finished mirror may be deleted at once.
// A request that the cutover rules say nothing about is allowed here and judged by its own rules.
func Allowed(s State, r Request) error {
	switch s {
	case Cutover:
		switch r {
		case ReqPause, ReqStop, ReqResnapshot, ReqUpdate, ReqDelete:
			return &Error{CodeCutoverOpen, "cancel the cutover first"}
		}
	case Finishing:
		if r != ReqRead {
			return &Error{CodeFinishCommit, "the cutover is past its point of no return"}
		}
	}
	return nil
}

// TableState is the state of one mirrored table.
type TableState string

// The states of a table.
const (
	TablePending      TableState = "pending"
	TableSnapshotting TableState = "snapshotting"
	TableMirrored     TableState = "mirrored"
	TableBlocked      TableState = "blocked"
	TableFailed       TableState = "failed"
	TableExcluded     TableState = "excluded"
	TableReleased     TableState = "released"
)

// TableFacts is one table as the readiness check sees it.
type TableFacts struct {
	Name          string
	State         TableState
	SkippedEvents int64
}

// Durability is the target database's durability setting (rule C19).
type Durability string

// The durability values.
const (
	DurAsync     Durability = "async"
	DurSync      Durability = "sync"
	DurSyncApply Durability = "syncApply"
)

// Facts is what a cutover request needs to know, read at the moment of the request.
type Facts struct {
	State                   State
	Tables                  []TableFacts
	TruncateDecisionWaiting bool
	RestoreEpochMatches     bool
	RecordPositionMatches   bool
	Durability              Durability
	EveryServerHasPackage   bool
	OwnerRoleExists         bool
}

// CheckReady is the gate of cutoverCdcMirror (section 6): it returns nil, or a 409 cutover_not_ready naming the first item that fails. The items are checked in the
// order of the design so that the answer is stable.
func CheckReady(f Facts) error {
	bad := func(item string) error { return &Error{CodeNotReady, item} }
	if f.State != Streaming {
		return bad("state:" + string(f.State))
	}
	for _, t := range f.Tables {
		switch t.State {
		case TableMirrored:
		case TableExcluded:
			if t.SkippedEvents != 0 {
				return bad("table_skipped_events:" + t.Name)
			}
		default:
			return bad("table_" + string(t.State) + ":" + t.Name)
		}
		if t.SkippedEvents != 0 {
			return bad("table_skipped_events:" + t.Name)
		}
	}
	if f.TruncateDecisionWaiting {
		return bad("truncate_decision_waiting")
	}
	if !f.RestoreEpochMatches {
		return bad("restore_epoch_changed")
	}
	if !f.RecordPositionMatches {
		return bad("progress_behind_record")
	}
	if f.Durability != DurSync && f.Durability != DurSyncApply {
		return bad("durability_async")
	}
	if !f.EveryServerHasPackage {
		return bad("package_missing")
	}
	if !f.OwnerRoleExists {
		return bad("owner_role_missing")
	}
	return nil
}
