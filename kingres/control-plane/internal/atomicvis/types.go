// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package atomicvis is the control-plane side of atomic visibility of distributed transactions (phase 8, part 1; design
// kingres/docs/design/phase8-atomic-visibility.md, seams kingres/docs/design/phase8-av-seams.md). Phase 8 is not released.
//
// kingresd does not run the protocol: the extension kingres_shard (0.11) does. This package decides when the extension's
// switches are turned, in which order, and what it refuses: the mode of a database (off, record, observe, enforce) as a staged task
// with the precondition of the design (4.1, 9.2), the readiness of the cluster and the expected settings that are pushed to every node
// (gaps are entered only by a task that first sets "not ready" and waits for every node to acknowledge), the kill switch, the
// reaction to a promotion, the alerts and the metrics.
//
// Everything that needs the extension goes through the Ext interface (seam.go); the SQL behind it is stated in the seams document, and
// the real implementation (pgext.go) checks every extension schema with extguard before it reads or calls anything in it. The tests use Fake.
package atomicvis

import (
	"fmt"
	"strconv"
	"strings"
)

// Mode is the mode of atomic visibility of a database.
type Mode string

// The modes, in the order of the staged rollout.
const (
	ModeOff     Mode = "off"
	ModeRecord  Mode = "record"
	ModeObserve Mode = "observe"
	ModeEnforce Mode = "enforce"
)

// Modes lists the modes from the lowest to the highest.
var Modes = []Mode{ModeOff, ModeRecord, ModeObserve, ModeEnforce}

// Rank is the position of the mode in the staged rollout, -1 for a value that is not a mode.
func (m Mode) Rank() int {
	for i, x := range Modes {
		if x == m {
			return i
		}
	}
	return -1
}

// Valid reports whether m is one of the four modes.
func (m Mode) Valid() bool { return m.Rank() >= 0 }

// Recording reports whether distributed transactions write their evidence rows in this mode.
func (m Mode) Recording() bool { return m.Rank() >= 1 }

// Next is the next stage up; ok is false for enforce and for a value that is not a mode.
func (m Mode) Next() (Mode, bool) {
	r := m.Rank()
	if r < 0 || r == len(Modes)-1 {
		return "", false
	}
	return Modes[r+1], true
}

// Scope is the scope of enforce (design 4.7): autocommit statements only, or also the read-only part of explicit transactions.
type Scope string

// The scopes.
const (
	ScopeAutocommit Scope = "autocommit"
	ScopeStatements Scope = "statements"
)

// Valid reports whether s is a scope.
func (s Scope) Valid() bool { return s == ScopeAutocommit || s == ScopeStatements }

// Action is what the origin does with a transaction whose prepare phase exceeded dtx_window.
type Action string

// The actions of dtx_window_action.
const (
	ActionCount    Action = "count"
	ActionRollback Action = "rollback"
)

// Valid reports whether a is an action.
func (a Action) Valid() bool { return a == ActionCount || a == ActionRollback }

// MinVersion is the first version of kingres_shard that has the atomic visibility objects.
const MinVersion = "0.11"

// VersionAtLeast compares two dotted numeric versions ("0.11", "0.11.1"); a version that does not parse is not at least anything.
func VersionAtLeast(v, min string) bool {
	a, ok1 := parseVersion(v)
	b, ok2 := parseVersion(min)
	if !ok1 || !ok2 {
		return false
	}
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	return true
}

func parseVersion(v string) ([]int, bool) {
	if v == "" {
		return nil, false
	}
	var out []int
	for _, p := range strings.Split(v, ".") {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// Node is one PostgreSQL instance of the cluster as the catalog (kingres.node) lists it.
type Node struct {
	ID      int32
	GroupID int32
	Host    string
	Port    int
	// Primary is true for the writable instance of its group.
	Primary bool
}

// MapGroup is the shard group that holds the catalog.
const MapGroup int32 = 0

func (n Node) String() string {
	role := "standby"
	if n.Primary {
		role = "primary"
	}
	return fmt.Sprintf("node %d (%s of group %d, %s:%d)", n.ID, role, n.GroupID, n.Host, n.Port)
}

// Subject of the tasks: the database (type "database", id the name), so that one task runs at a time per database and not while another database task runs on it.
const (
	SubjectType = "database"
	// KindSetMode is the task kind of a change of mode.
	KindSetMode = "atomicVisibility.setMode"
)

// Problem codes: the strings of the contract (0.36.0), kept here so that the code of a task failure and of a refusal is one.
const (
	CodeVersionUnsupported = "av_version_unsupported"
	CodeNodeUnreachable    = "av_node_unreachable"
	CodeClusterNotReady    = "av_cluster_not_ready"
	CodeSettingsDiffer     = "av_settings_differ"
	CodeWindowAction       = "av_window_action"
	CodeOverrunRecent      = "av_overrun_recent"
	CodePreparedTooOld     = "av_prepared_too_old"
	CodeInvalidTransition  = "av_invalid_transition"
	CodeAckTimeout         = "av_ack_timeout"
)
