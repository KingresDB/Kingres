// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"
)

// Settings are the settings of kingres_shard that the control plane reads, checks and compares across nodes (design 4.1, 4.3, 9.2). The names
// of the settings in PostgreSQL carry the prefix "kingres_shard."; the field comments give the name without it.
type Settings struct {
	// DtxWindow (dtx_window): the longest prepare phase the origin accepts; the proof of 4.6 needs it.
	DtxWindow time.Duration
	// DtxWindowAction (dtx_window_action): count (record and observe) or rollback (enforce).
	DtxWindowAction Action
	// Slop (av_slop): the longest acquisition span of a round.
	Slop time.Duration
	// WaitTimeout (av_wait_timeout): the longest a statement waits for a decided transaction.
	WaitTimeout time.Duration
	// MaxRounds (av_max_rounds): the most rounds of one statement.
	MaxRounds int
	// YoungWait (av_young_wait): the longest a statement waits for a young node.
	YoungWait time.Duration
	// MemberRetention (dtx_member_retention): the age before a member row may be deleted.
	MemberRetention time.Duration
	// MemberMaxRows (dtx_member_max_rows): the row cap of dtx_member per node.
	MemberMaxRows int64
	// MaxParts (av_max_parts): the most participants of one distributed transaction that is recorded.
	MaxParts int
	// AvoidRepartition (atomic_visibility_avoid_repartition) and Strict (atomic_visibility_strict) are statement-level switches that the
	// control plane only shows.
	AvoidRepartition bool
	Strict           bool
}

// Defaults returns the defaults of the design: dtx_window 1 s, av_slop 500 ms, av_wait_timeout 5 s, av_max_rounds 20, av_young_wait 6 s,
// dtx_member_retention 60 s, dtx_member_max_rows 5 000 000, av_max_parts 16. dtx_window_action is count: the switch to enforce sets rollback.
func Defaults() Settings {
	return Settings{
		DtxWindow:        time.Second,
		DtxWindowAction:  ActionCount,
		Slop:             500 * time.Millisecond,
		WaitTimeout:      5 * time.Second,
		MaxRounds:        20,
		YoungWait:        6 * time.Second,
		MemberRetention:  60 * time.Second,
		MemberMaxRows:    5_000_000,
		MaxParts:         16,
		AvoidRepartition: true,
	}
}

// Wt is the window of the report: 2 * (dtx_window + slop), 3 s by default. It is derived, never set (the precondition vi of 4.6, Wt/2 >= dtx_window +
// slop, then holds by construction).
func (s Settings) Wt() time.Duration { return 2 * (s.DtxWindow + s.Slop) }

// Bounds of the values.
const (
	minDtxWindow = 100 * time.Millisecond
	maxDtxWindow = 30 * time.Second
	minSlop      = 10 * time.Millisecond
	maxSlop      = 5 * time.Second
	maxWait      = 10 * time.Minute
	maxRounds    = 1000
	minMaxRows   = 1000
	maxMaxRows   = 1_000_000_000
	minParts     = 2
	maxParts     = 16
	maxRetention = 24 * time.Hour
)

// Problem is one thing wrong with the settings.
type Problem struct {
	// Setting is the name of the setting in PostgreSQL ("kingres_shard.dtx_window").
	Setting string
	Message string
}

func (p Problem) Error() string { return p.Setting + ": " + p.Message }

// Validate checks every value against its bound and the relations between them (design 4.1, 4.3, 4.6); it returns every problem, in a fixed order.
func (s Settings) Validate() []Problem {
	var out []Problem
	add := func(name, format string, a ...any) {
		out = append(out, Problem{"kingres_shard." + name, fmt.Sprintf(format, a...)})
	}
	if s.DtxWindow < minDtxWindow || s.DtxWindow > maxDtxWindow {
		add("dtx_window", "must be between %s and %s (it is %s)", minDtxWindow, maxDtxWindow, s.DtxWindow)
	}
	if !s.DtxWindowAction.Valid() {
		add("dtx_window_action", "must be count or rollback (it is %q)", string(s.DtxWindowAction))
	}
	if s.Slop < minSlop || s.Slop > maxSlop {
		add("av_slop", "must be between %s and %s (it is %s)", minSlop, maxSlop, s.Slop)
	}
	if s.WaitTimeout < s.Slop || s.WaitTimeout > maxWait {
		add("av_wait_timeout", "must be between av_slop (%s) and %s (it is %s)", s.Slop, maxWait, s.WaitTimeout)
	}
	if s.MaxRounds < 1 || s.MaxRounds > maxRounds {
		add("av_max_rounds", "must be between 1 and %d (it is %d)", maxRounds, s.MaxRounds)
	}
	// A young node stays young for Wt + dtx_window; a statement that waits less than that fails after every failover.
	if need := s.Wt() + s.DtxWindow; s.YoungWait < need || s.YoungWait > maxWait {
		add("av_young_wait", "must be between Wt + dtx_window (%s) and %s (it is %s)", need, maxWait, s.YoungWait)
	}
	// The member row stays at least 2 * Wt: a reader's window must find the rows it needs (4.1, M1).
	if s.MemberRetention < 2*s.Wt() || s.MemberRetention > maxRetention {
		add("dtx_member_retention", "must be between 2 * Wt (%s) and %s (it is %s)", 2*s.Wt(), maxRetention, s.MemberRetention)
	}
	if s.MemberMaxRows < minMaxRows || s.MemberMaxRows > maxMaxRows {
		add("dtx_member_max_rows", "must be between %d and %d (it is %d)", minMaxRows, maxMaxRows, s.MemberMaxRows)
	}
	if s.MaxParts < minParts || s.MaxParts > maxParts {
		add("av_max_parts", "must be between %d and %d, the participants are written into the 200 character gid (it is %d)", minParts, maxParts, s.MaxParts)
	}
	return out
}

// SettingsHashVersion starts the text that is hashed; a change of the rule changes it.
const SettingsHashVersion = "kingres-av-settings/3"

// SettingsHash is the hash that every node reports as its own and that the cluster state carries as the expected one (design 4.1: record, dtx_window, av_slop,
// dtx_member_retention, dtx_window_action; N1 and the review M3: a node with another slop or retention has another Wt). The version of the extension is not part
// of it: the mode is gated on the objects a node has, not on a version number (owner decision R-INT-1), and a hash that held the version would make two nodes at two
// versions differ although they run the same protocol. The text is
//
//	kingres-av-settings/3\nrecord=<on|off>\ndtx_window_ms=<n>\nav_slop_ms=<n>\ndtx_member_retention_ms=<n>\ndtx_window_action=<count|rollback>\n
//
// and the hash is the first 32 hexadecimal digits of its SHA-256. The extension computes the same (the seams document has a test vector).
func SettingsHash(record bool, window, slop, retention time.Duration, action Action) string {
	rec := "off"
	if record {
		rec = "on"
	}
	text := fmt.Sprintf("%s\nrecord=%s\ndtx_window_ms=%d\nav_slop_ms=%d\ndtx_member_retention_ms=%d\ndtx_window_action=%s\n", SettingsHashVersion, rec, window.Milliseconds(), slop.Milliseconds(), retention.Milliseconds(), string(action))
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}
