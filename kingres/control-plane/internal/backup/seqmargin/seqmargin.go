// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package seqmargin computes what a sequence is raised to after a restore (design 13.5): the values that a sequence handed out after the restore point must not be handed
// out again, so each sequence is set to the larger of what the restore gave back and the last value it had when the clients were put out, plus a margin that comes from the
// use that was observed. "Larger" is in the direction of the sequence: a sequence with a negative increment counts down, and its margin is taken below, never above. A sequence
// is never set outside its own minimum and maximum: one that has less room than the margin is set to its limit and reported (Raise.Short) instead of being refused after the
// point of no return.
package seqmargin

import (
	"fmt"
	"math"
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

// Seq is one sequence as a reading saw it: the last value and what bounds and steps it (pg_sequences). Zeros in the other fields (a reading from before they were kept) mean
// an ascending sequence by 1 without limits of its own.
type Seq struct {
	Last      int64
	Increment int64
	Min, Max  int64
	Cycle     bool
	// NeverCalled: the sequence had handed out nothing (Last is the value before its first).
	NeverCalled bool
}

// Reading is every sequence at one moment.
type Reading map[Key]Seq

func (s Seq) up() bool { return s.Increment >= 0 }

func (s Seq) lo() int64 {
	if s.Min == 0 && s.Max == 0 {
		return math.MinInt64
	}
	return s.Min
}

func (s Seq) hi() int64 {
	if s.Min == 0 && s.Max == 0 {
		return math.MaxInt64
	}
	return s.Max
}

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

// marginOf is Margin for the use of one sequence, counted in its own direction.
func marginOf(first, final Seq) int64 {
	if final.up() {
		return Margin(first.Last, final.Last)
	}
	return Margin(final.Last, first.Last)
}

// Raise is one sequence that the restore sets forward (below, for a sequence that counts down).
type Raise struct {
	Key      Key
	Restored int64
	Final    int64
	To       int64
	// Short says that the sequence has less room than the margin: it is set to its limit (To) and the values from the restore point on are not all out of reach, or it
	// cannot be moved at all. Cycle tells that it will wrap round then.
	Short bool
	Cycle bool
	// Down is a sequence that counts down.
	Down bool
}

func addSat(a, b int64) int64 {
	if a > 0 && b > math.MaxInt64-a {
		return math.MaxInt64
	}
	return a + b
}

func subSat(a, b int64) int64 {
	if a < 0 && b > a-math.MinInt64 {
		return math.MinInt64
	}
	return a - b
}

// Plan lists, for every sequence of the final reading, what it must be set to: the restored value or the final value moved on by the margin, whichever is further in the
// direction of the sequence, but inside its limits. A sequence that the restored database does not have (it was made after the point) is not in restored and is not raised
// (it does not exist there). restored may hold a sequence that the readings do not know (made before the readings and not read): it is left alone. The limits that count are
// those of the restored database, which is the one that is set.
func Plan(first, final, restored Reading) []Raise {
	var out []Raise
	for k, f := range final {
		r, ok := restored[k]
		if !ok || f.NeverCalled {
			// not in the restored database, or it handed out nothing before the clients were put out: there is nothing to keep clear of
			continue
		}
		m := marginOf(first[k], f)
		rr := Raise{Key: k, Restored: r.Last, Final: f.Last, Cycle: r.Cycle, Down: !r.up()}
		if r.up() {
			want := addSat(f.Last, m)
			to := want
			if r.Last > to {
				to = r.Last
			}
			if to > r.hi() {
				to, rr.Short = r.hi(), true
			}
			rr.To = to
		} else {
			want := subSat(f.Last, m)
			to := want
			if r.Last < to {
				to = r.Last
			}
			if to < r.lo() {
				to, rr.Short = r.lo(), true
			}
			rr.To = to
		}
		out = append(out, rr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key.String() < out[j].Key.String() })
	return out
}

// Moves says that the raise changes the sequence.
func (r Raise) Moves() bool {
	if r.Down {
		return r.To < r.Restored
	}
	return r.To > r.Restored
}

// Jump is how far the raise moves the sequence.
func (r Raise) Jump() int64 {
	d := r.To - r.Restored
	if d < 0 {
		d = -d
	}
	if d < 0 { // overflow of the distance
		return math.MaxInt64
	}
	return d
}

// Needed returns the raises that change a sequence.
func Needed(all []Raise) []Raise {
	var out []Raise
	for _, r := range all {
		if r.Moves() {
			out = append(out, r)
		}
	}
	return out
}

// Shorts returns the raises of the sequences that have less room than the margin (reported, never refused).
func Shorts(all []Raise) []Raise {
	var out []Raise
	for _, r := range all {
		if r.Short {
			out = append(out, r)
		}
	}
	return out
}

// Summary says how many sequences were raised and the largest jump, for the report.
func Summary(all []Raise) (raised int, largest int64) {
	for _, r := range Needed(all) {
		raised++
		if j := r.Jump(); j > largest {
			largest = j
		}
	}
	return raised, largest
}
