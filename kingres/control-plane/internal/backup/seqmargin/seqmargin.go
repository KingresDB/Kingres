// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package seqmargin computes what a sequence is raised to after a restore (design 13.5): the values that a sequence handed out after the restore point must not be handed
// out again, so each sequence is set to the larger of what the restore gave back and the last value it had when the clients were put out, plus a margin that comes from the
// use that was observed.
package seqmargin

import (
	"fmt"
	"sort"
)

// MinMargin is the smallest margin: a sequence that was not used between the two readings still leaves room for the 32 values that PostgreSQL logs ahead, and the rule
// says at least 1000.
const MinMargin int64 = 1000

// Prelog is the number of values that a sequence writes to the WAL ahead of use (SEQ_LOG_VALS).
const Prelog int64 = 32

// Key names one sequence of one database on the primary of one group.
type Key struct {
	Group    int
	Database string
	Schema   string
	Name     string
}

func (k Key) String() string {
	return fmt.Sprintf("group %d, %s.%s.%s", k.Group, k.Database, k.Schema, k.Name)
}

// Reading is the last_value of every sequence at one moment.
type Reading map[Key]int64

// Margin is the margin for one sequence: at least MinMargin, at least ten times the use between the first reading (step 3) and the final one (the end of step 4), which is
// the observed rate times the time between the readings times ten, and at least the values that a sequence pre-logs. A sequence that went backwards between the readings
// (it was reset) counts as not used.
func Margin(first, final int64) int64 {
	m := MinMargin
	if used := final - first; used > 0 && used <= (1<<62)/10 {
		if t := used * 10; t > m {
			m = t
		}
	}
	if Prelog > m {
		m = Prelog
	}
	return m
}

// Raise is one sequence that the restore sets forward.
type Raise struct {
	Key      Key
	Restored int64
	Final    int64
	To       int64
}

// Plan lists, for every sequence of the final reading, what it must be set to: max(restored, final + margin). A sequence that the restored database does not have (it was
// made after the point) is not in restored and is not raised (it does not exist there). restored may hold a sequence that the readings do not know (made before the
// readings and not read): it is left alone.
func Plan(first, final, restored Reading) []Raise {
	var out []Raise
	for k, f := range final {
		r, ok := restored[k]
		if !ok {
			continue
		}
		to := f + Margin(first[k], f)
		if r > to {
			to = r
		}
		out = append(out, Raise{Key: k, Restored: r, Final: f, To: to})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key.String() < out[j].Key.String() })
	return out
}

// Needed returns the raises that change a sequence (To above Restored).
func Needed(all []Raise) []Raise {
	var out []Raise
	for _, r := range all {
		if r.To > r.Restored {
			out = append(out, r)
		}
	}
	return out
}

// Summary says how many sequences were raised and the largest jump, for the report.
func Summary(all []Raise) (raised int, largest int64) {
	for _, r := range Needed(all) {
		raised++
		if j := r.To - r.Restored; j > largest {
			largest = j
		}
	}
	return raised, largest
}
