// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Going back to a snapshot of a database (design section 13): the request, the three methods, the comparison of the settings of 13.2 and the texts of 13.5, as pure
// functions so that each rule is a row of a table test. The statements and the task are in internal/ops.

// The methods of a going back (C-d, R-P23-1). There is no default: a request without one is refused.
const (
	GoBackSwap     = "swap"
	GoBackCopy     = "copy"
	GoBackCopyOpen = "copyOpen"
)

// The acknowledgements that a going back accepts.
const AckLogicalSlotsLeft = "logicalSlotsLeft"

// GoBackMethods are the three methods in the order the plan shows them.
var GoBackMethods = []string{GoBackSwap, GoBackCopy, GoBackCopyOpen}

// ValidGoBackMethod says whether m is one of the three methods.
func ValidGoBackMethod(m string) bool {
	for _, k := range GoBackMethods {
		if k == m {
			return true
		}
	}
	return false
}

// GoBackRequest is the body of revertDatabaseToSnapshot (13.1, 17.2); Database and Snapshot are those of the path.
type GoBackRequest struct {
	Database    string   `json:"-"`
	Snapshot    int64    `json:"-"`
	Method      string   `json:"method"`
	Confirm     string   `json:"confirm"`
	Acknowledge []string `json:"acknowledge,omitempty"`
}

// Acknowledged says whether the request carries the acknowledgement.
func (r GoBackRequest) Acknowledged(code string) bool {
	for _, a := range r.Acknowledge {
		if a == code {
			return true
		}
	}
	return false
}

// SettingsOfDatabase is the part of the settings of a database that a going back compares (13.2, R5): these only ever change one way, so the database cannot be put back
// to where they were without losing the change.
type SettingsOfDatabase struct {
	Sharding   bool
	Buckets    int
	LedgerMode string
	// Extensions are the extensions of the database with their versions.
	Extensions map[string]string
}

// SettingsDifferences says, in words, how the live settings differ from those recorded with the snapshot; empty means they are equal (409 settings_changed otherwise).
func SettingsDifferences(snap, live SettingsOfDatabase) []string {
	var out []string
	if snap.Sharding != live.Sharding {
		out = append(out, fmt.Sprintf("sharding was %t and is %t", snap.Sharding, live.Sharding))
	}
	if snap.Buckets != live.Buckets {
		out = append(out, fmt.Sprintf("the bucket count was %d and is %d", snap.Buckets, live.Buckets))
	}
	if snap.LedgerMode != live.LedgerMode {
		out = append(out, fmt.Sprintf("the ledger mode was %q and is %q", snap.LedgerMode, live.LedgerMode))
	}
	names := map[string]bool{}
	for n := range snap.Extensions {
		names[n] = true
	}
	for n := range live.Extensions {
		names[n] = true
	}
	list := make([]string, 0, len(names))
	for n := range names {
		list = append(list, n)
	}
	sort.Strings(list)
	for _, n := range list {
		sv, sok := snap.Extensions[n]
		lv, lok := live.Extensions[n]
		switch {
		case sok && !lok:
			out = append(out, fmt.Sprintf("extension %s %s was installed and is not now", n, sv))
		case !sok && lok:
			out = append(out, fmt.Sprintf("extension %s %s is installed now and was not then", n, lv))
		case sv != lv:
			out = append(out, fmt.Sprintf("extension %s was version %s and is version %s", n, sv, lv))
		}
	}
	return out
}

// GoBackFacts are the numbers that the texts of 13.5 item 0 print.
type GoBackFacts struct {
	Snapshot int64
	// Bytes is the size of the snapshot on every server (the copy that becomes live, and the kept state of the old live database is of the live size).
	Bytes int64
	// ClosedSeconds is the estimated closed window and CopySeconds the estimated copy; At is the time the database goes back.
	ClosedSeconds int64
	CopySeconds   int64
	At            time.Time
}

// GoBackText is the confirmation text of the method (13.5 item 0): what the method does to the snapshot, what it costs and when it takes effect.
func GoBackText(method string, f GoBackFacts) string {
	at := f.At.UTC().Format(time.RFC3339)
	switch method {
	case GoBackSwap:
		return fmt.Sprintf("Snapshot #%d becomes the live database and is no longer a snapshot; nothing is copied; the database is closed for about %d seconds from the moment you confirm.", f.Snapshot, f.ClosedSeconds)
	case GoBackCopy:
		return fmt.Sprintf("A full copy of snapshot #%d (%d bytes on every server and standby) becomes the live database; the snapshot stays; one more snapshot of the size of the old live database is kept on every server; the database is closed from the moment you confirm for about %d seconds while the copy is made, and goes back at about %s.", f.Snapshot, f.Bytes, f.CopySeconds, at)
	case GoBackCopyOpen:
		return fmt.Sprintf("A full copy of snapshot #%d (%d bytes on every server and standby) is made while the database stays in use, for about %d seconds, and the database goes back at the closure after that, at about %s (a closure of a few seconds); everything written until then is dropped as well, and an application that must not write after your decision has to be stopped by you. While the copy runs the servers write out everything in memory twice and use the disks heavily, commits can be slower, replicas read stale data, and the standbys apply nothing else while they copy; the method is refused when any database uses the strictest write confirmation (syncApply); the snapshot stays; one more snapshot of the size of the old live database is kept on every server.", f.Snapshot, f.Bytes, f.CopySeconds, at)
	}
	return ""
}

// GoBackLost are the pieces of 13.5 items 1 to 7 in the words of the plan, for a snapshot taken at takenAt.
func GoBackLost(takenAt time.Time, now time.Time) []string {
	age := now.Sub(takenAt).Round(time.Second)
	return []string{
		fmt.Sprintf("Every write since %s (%s ago) disappears from the database. It is kept in the snapshot before going back, which does not expire by itself: it stays on every server and standby until you delete it.", takenAt.UTC().Format(time.RFC3339), age),
		"Sequences go back with the data: identity and serial values issued after the snapshot are issued again.",
		"Objects created since are gone and objects dropped since are back; the owner, the grants and the settings of the database are not rewound.",
		"Every session on every server is ended, and so is every session on a standby that reads the old database.",
		"The warm tables of memory warm-up are cold and their policies are bound again.",
		"A logical consumer (a slot, a subscription) stays attached to the database that was live, which is now the kept snapshot.",
	}
}

// KeptStateLabel is the label of the snapshot that keeps the state before a going back.
func KeptStateLabel(chosen string) string {
	chosen = strings.TrimSpace(chosen)
	if chosen == "" {
		return "before going back"
	}
	l := "before going back to " + chosen
	if r := []rune(l); len(r) > SnapshotMaxLabel {
		l = string(r[:SnapshotMaxLabel])
	}
	return l
}

// The task mark of a going back that has passed its point of no return (13.3 step 11).
const GoBackCommitStart = "goback-committed:"
