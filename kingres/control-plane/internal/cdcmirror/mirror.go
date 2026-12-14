// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdcmirror is the pure part of the life of a mirror (design phase 25, section 6 and rules C4, C8, E4): which request is allowed in which state and where it
// leads, what a blocked table does to the mirror (decisions P25-6 and P25-11), the setting onTruncate and its per-table override, and the drift check's rule for a quiet
// range. It holds no connection, no clock and no record: the keeper reads the records, asks this package, and writes the answer.
//
// The cutover's own edges and request rules are in package cdccutover; this package calls it for them.
package cdcmirror

import (
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
)

// State and Error are those of the cutover package, so that there is one list of states and one error type with a code.
type (
	State = cdccutover.State
	Error = cdccutover.Error
)

// The states (section 6).
const (
	Draft        = cdccutover.Draft
	Preflight    = cdccutover.Preflight
	Ready        = cdccutover.Ready
	Preparing    = cdccutover.Preparing
	Snapshotting = cdccutover.Snapshotting
	Streaming    = cdccutover.Streaming
	Degraded     = cdccutover.Degraded
	Paused       = cdccutover.Paused
	Stopping     = cdccutover.Stopping
	Stopped      = cdccutover.Stopped
	Cutover      = cdccutover.Cutover
	Finishing    = cdccutover.Finishing
	Finished     = cdccutover.Finished
	Broken       = cdccutover.Broken
	Failed       = cdccutover.Failed
)

// Request is a request of an administrator against a mirror.
type Request string

// The requests of the lifecycle (the names are the operation ids of the contract, section 16).
const (
	ReqPreflight    Request = "preflightCdcMirror"
	ReqStart        Request = "startCdcMirror"
	ReqPause        Request = "pauseCdcMirror"
	ReqResume       Request = "resumeCdcMirror"
	ReqStop         Request = "stopCdcMirror"
	ReqResnapshot   Request = "resnapshotCdcMirror"
	ReqUpdate       Request = "updateCdcMirror"
	ReqDelete       Request = "deleteCdcMirror"
	ReqSettings     Request = "updateCdcMirrorSettings"
	ReqExcludeTable Request = "excludeCdcTable"
	ReqRetryTable   Request = "retryCdcTable"
	ReqApplyTrunc   Request = "applyCdcTruncate"
	ReqRelease      Request = "releaseCdcMirrorTables"
)

// Codes of the lifecycle answers.
const (
	CodeInvalidState       = "invalid_state"
	CodeSettingsNotApplic  = "settings_not_applicable"
	CodeTableBlocked       = "table_blocked"
	CodeResnapshotRequired = "resnapshot_required"
	CodeMirrorActive       = "mirror_active"
	CodeNothingToApply     = "nothing_to_apply"
	CodeTableBusy          = "table_busy"
)

func bad(s State, r Request) error {
	return &Error{Code: CodeInvalidState, Detail: fmt.Sprintf("%s is not possible while the mirror is %s", r, s)}
}

// Apply returns the state that a request leads to, or the answer that refuses it. Requests that move no state (a settings change, a table decision) return the same state.
// The cutover's rules (cutover_open, finish_committed) come first.
func Apply(s State, r Request) (State, error) {
	if err := cdccutover.Allowed(s, cdccutover.Request(r)); err != nil {
		return s, err
	}
	switch r {
	case ReqPreflight:
		if s == Draft || s == Ready || s == Failed {
			return Preflight, nil
		}
	case ReqStart:
		if s == Ready {
			return Preparing, nil
		}
	case ReqPause:
		switch s {
		case Snapshotting, Streaming, Degraded:
			return Paused, nil
		}
	case ReqResume:
		if s == Paused {
			// where it goes is decided by the tables: snapshotting while one is, streaming otherwise; the keeper asks ResumeState
			return Streaming, nil
		}
	case ReqStop:
		switch s {
		case Snapshotting, Streaming, Degraded, Paused, Broken, Preparing:
			return Stopping, nil
		}
	case ReqResnapshot:
		switch s {
		case Streaming, Degraded, Paused, Broken:
			return Snapshotting, nil
		}
	case ReqUpdate:
		if s == Draft || s == Ready || s == Paused {
			return s, nil
		}
		return s, &Error{Code: CodeMirrorActive, Detail: string(r) + " needs a draft, ready or paused mirror"}
	case ReqDelete:
		switch s {
		case Draft, Ready, Stopped, Finished, Failed:
			return s, nil
		}
		return s, &Error{Code: CodeMirrorActive, Detail: string(r) + " needs a mirror that is not active"}
	case ReqSettings:
		if SettingsApplicable(s) {
			return s, nil
		}
		return s, &Error{Code: CodeSettingsNotApplic, Detail: "the setting has no meaning in the state " + string(s)}
	case ReqExcludeTable, ReqRetryTable, ReqApplyTrunc:
		switch s {
		case Snapshotting, Streaming, Degraded, Paused:
			return s, nil
		}
	case ReqRelease:
		return s, nil
	}
	return s, bad(s, r)
}

// SettingsApplicable says whether onTruncate and its per-table override can be changed in the state (section 6): on a running mirror, a paused one and one in cutover.
func SettingsApplicable(s State) bool {
	switch s {
	case Snapshotting, Streaming, Degraded, Paused, Cutover:
		return true
	}
	return false
}

// OtherSettingsApplicable says whether the settings that only a quiet mirror may change (onBlockedTable, nameCase, snapshotMode) can be changed: draft, ready or paused.
func OtherSettingsApplicable(s State) bool { return s == Draft || s == Ready || s == Paused }

// TableState is the state of one table.
type TableState = cdccutover.TableState

// The table states.
const (
	TablePending      = cdccutover.TablePending
	TableSnapshotting = cdccutover.TableSnapshotting
	TableMirrored     = cdccutover.TableMirrored
	TableBlocked      = cdccutover.TableBlocked
	TableFailed       = cdccutover.TableFailed
	TableExcluded     = cdccutover.TableExcluded
	TableReleased     = cdccutover.TableReleased
)

// OnTruncate is the setting of E4, on the mirror and as a per-table override.
type OnTruncate string

// The values.
const (
	TruncBlock   OnTruncate = "block"
	TruncApply   OnTruncate = "apply"
	TruncInherit OnTruncate = "" // a table's override that is not set
)

// OnBlocked is the setting of C4 (decision P25-11).
type OnBlocked string

// The values.
const (
	BlockedPause OnBlocked = "pause"
	BlockedSkip  OnBlocked = "skip"
)

// EffectiveOnTruncate is the setting a table follows: its own override, or the mirror's.
func EffectiveOnTruncate(mirror, table OnTruncate) OnTruncate {
	if table == TruncApply || table == TruncBlock {
		return table
	}
	if mirror == TruncApply {
		return TruncApply
	}
	return TruncBlock // the default of decision P25-6
}

// Table is a table as the decision about an event sees it.
type Table struct {
	Name          string
	State         TableState
	OnTruncate    OnTruncate
	SkippedEvents int64
	// ApprovedTruncateAt is true when applyCdcTruncate recorded a one-shot approval for the position of the transaction being decided.
	ApprovedTruncateAt bool
}

// Action is what the applier does at a transaction boundary.
type Action string

// The actions.
const (
	ActApply Action = "apply"
	// ActApplyTruncate applies the transaction with its truncate, shown in the journal as truncate_applied.
	ActApplyTruncate Action = "apply_truncate"
	// ActPauseMirror stops the mirror before the transaction (state paused, code table_blocked), nothing of it applied.
	ActPauseMirror Action = "pause_mirror"
	// ActSkipEvents skips the events of a blocked table inside the transaction and counts them (onBlockedTable = skip): the one case where a source transaction is applied in part.
	ActSkipEvents Action = "skip_events"
	// ActRestartSnapshot restarts the snapshot of a table that is snapshotting when a truncate arrives for it.
	ActRestartSnapshot Action = "restart_snapshot"
)

// Decision is the result of deciding an event of a table at a transaction boundary.
type Decision struct {
	Action Action
	// Block says that the table becomes blocked, with Code, at this position.
	Block bool
	Code  string
	// MirrorState is the state the mirror goes to ("" for no change).
	MirrorState State
	// Consumed says that the one-shot approval is used up.
	Consumed bool
}

// OnTruncateEvent decides a truncate event of a table (rules C4 and E4, decisions P25-6 and P25-11).
func OnTruncateEvent(mirror OnTruncate, onBlocked OnBlocked, t Table) Decision {
	switch t.State {
	case TableSnapshotting:
		return Decision{Action: ActRestartSnapshot}
	case TableExcluded, TableReleased:
		return Decision{Action: ActSkipEvents}
	case TableBlocked:
		if t.ApprovedTruncateAt {
			return Decision{Action: ActApplyTruncate, Consumed: true}
		}
		return blockedDecision(onBlocked)
	}
	if t.ApprovedTruncateAt {
		return Decision{Action: ActApplyTruncate, Consumed: true}
	}
	if EffectiveOnTruncate(mirror, t.OnTruncate) == TruncApply {
		return Decision{Action: ActApplyTruncate}
	}
	d := blockedDecision(onBlocked)
	d.Block, d.Code = true, "truncate_seen"
	return d
}

func blockedDecision(onBlocked OnBlocked) Decision {
	if onBlocked == BlockedSkip {
		return Decision{Action: ActSkipEvents, MirrorState: Degraded}
	}
	return Decision{Action: ActPauseMirror, MirrorState: Paused}
}

// OnBlockingAnomaly decides what the mirror does when a table becomes blocked by an anomaly (a structure change, unexpected_duplicate, row_missing, change_not_carried).
func OnBlockingAnomaly(onBlocked OnBlocked, code string) Decision {
	d := blockedDecision(onBlocked)
	d.Block, d.Code = true, code
	return d
}

// OnDataEvent decides an insert, update, delete or snapshot read of a table: events of a blocked table pause the mirror (the transaction is not applied) or are skipped.
func OnDataEvent(onBlocked OnBlocked, t Table) Decision {
	switch t.State {
	case TableBlocked:
		return blockedDecision(onBlocked)
	case TableExcluded, TableReleased:
		return Decision{Action: ActSkipEvents}
	}
	return Decision{Action: ActApply}
}

// SkippedCounts says whether a skip is counted against a table: only the tables that are blocked (an excluded table's events are not its debt).
func SkippedCounts(t Table) bool { return t.State == TableBlocked }

// ResumeCheck is the gate of a plain resumeCdcMirror: a mirror that paused because of a blocked table would block again at once, so it answers 409 table_blocked naming
// the table (section 6, E4). The state it resumes to is Snapshotting while a table is, Degraded while one is blocked under skip, else Streaming.
func ResumeCheck(onBlocked OnBlocked, tables []Table) (State, error) {
	snap, blocked := false, false
	for _, t := range tables {
		switch t.State {
		case TableBlocked:
			if onBlocked != BlockedSkip {
				return Paused, &Error{Code: CodeTableBlocked, Detail: t.Name}
			}
			blocked = true
		case TableSnapshotting, TablePending:
			snap = true
		}
	}
	switch {
	case snap:
		return Snapshotting, nil
	case blocked:
		return Degraded, nil
	}
	return Streaming, nil
}

// RetryCheck is retryCdcTable: allowed for a table that is failed (never applied) or blocked with no skipped events; a table that skipped events is never resumed without a
// re-snapshot (409 resnapshot_required).
func RetryCheck(t Table) error {
	switch t.State {
	case TableFailed:
		return nil
	case TableBlocked:
		if t.SkippedEvents == 0 {
			return nil
		}
		return &Error{Code: CodeResnapshotRequired, Detail: t.Name}
	}
	return &Error{Code: CodeInvalidState, Detail: "retryCdcTable needs a failed or blocked table"}
}

// ApplyTruncateCheck is applyCdcTruncate: the table is blocked with truncate_seen and skipped nothing (the mirror paused before the transaction). A table that did skip
// events answers 409 resnapshot_required.
func ApplyTruncateCheck(t Table, blockedCode string) error {
	if t.State != TableBlocked || blockedCode != "truncate_seen" {
		return &Error{Code: CodeNothingToApply, Detail: t.Name + " has no blocked truncate"}
	}
	if t.SkippedEvents != 0 {
		return &Error{Code: CodeResnapshotRequired, Detail: t.Name}
	}
	return nil
}

// ResnapshotTableState is the state of a table that is re-snapshotted: it is blocked first if it is not, truncated and reloaded (decision P25-8), and the request names
// acknowledge table_unavailable:<table>. A truncate that blocked it is not applied; the mirror resumes past that transaction with the table snapshotting.
func ResnapshotTableState(t Table) TableState {
	switch t.State {
	case TableExcluded, TableReleased:
		return t.State
	}
	return TableSnapshotting
}

// AckTableUnavailable is the acknowledgement that a re-snapshot needs for a table.
func AckTableUnavailable(table string) string { return "table_unavailable:" + table }

// MayBecomeMirrored says whether a table that finished its snapshot may go back to strict mode: only once the committed position has passed the snapshot's mark
// (section 7, mirrored_at). markPassed is the keeper's comparison of the two positions of the kind.
func MayBecomeMirrored(t Table, snapshotCompleted, markPassed bool) bool {
	return t.State == TableSnapshotting && snapshotCompleted && markPassed
}

// MirrorStateAfterTables derives the mirror's running state from its tables: snapshotting while any table is pending or snapshotting, degraded while a table is blocked or
// failed under skip, else streaming. Under pause a blocked table pauses the mirror before this is asked.
func MirrorStateAfterTables(onBlocked OnBlocked, tables []Table) State {
	snap, bad := false, false
	for _, t := range tables {
		switch t.State {
		case TablePending, TableSnapshotting:
			snap = true
		case TableBlocked, TableFailed:
			bad = true
		}
	}
	switch {
	case snap:
		return Snapshotting
	case bad && onBlocked == BlockedSkip:
		return Degraded
	}
	return Streaming
}
