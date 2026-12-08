// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package seqmargin

import "testing"

func TestTheMarginFollowsTheObservedUse(t *testing.T) {
	for _, c := range []struct {
		name         string
		first, final int64
		want         int64
	}{
		{"not used", 500, 500, 1000},
		{"a little used", 500, 520, 1000},
		{"ten times the use is above 1000", 1000, 1500, 5000},
		{"exactly at the floor", 0, 100, 1000},
		{"just above the floor", 0, 101, 1010},
		{"a sequence that was reset between the readings is not used", 5000, 10, 1000},
		{"a huge use does not overflow", 0, 1 << 62, 1000},
	} {
		got := Margin(c.first, c.final)
		if c.name == "a huge use does not overflow" {
			if got < 1000 {
				t.Errorf("%s: %d", c.name, got)
			}
			continue
		}
		if got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	if Margin(0, 0) < Prelog {
		t.Error("the margin is below the values that a sequence pre-logs")
	}
}

func TestPlanSetsEachSequenceAboveWhatWasIssued(t *testing.T) {
	a := Key{Group: 1, Database: "shop", Schema: "public", Name: "orders_id_seq"}
	b := Key{Group: 1, Database: "shop", Schema: "public", Name: "idle_seq"}
	c := Key{Group: 2, Database: "shop", Schema: "public", Name: "new_seq"}
	d := Key{Group: 2, Database: "shop", Schema: "public", Name: "ahead_seq"}
	first := rd(map[Key]int64{a: 9000, b: 100, d: 50})
	final := rd(map[Key]int64{a: 9500, b: 100, c: 7, d: 60})
	restored := rd(map[Key]int64{a: 8000, b: 100, d: 90_000})
	got := Plan(first, final, restored)
	by := map[Key]Raise{}
	for _, r := range got {
		by[r.Key] = r
	}
	if r := by[a]; r.To != 9500+5000 {
		t.Errorf("a busy sequence: %+v", r)
	}
	if r := by[b]; r.To != 100+1000 || r.To <= r.Restored {
		t.Errorf("an idle sequence still gets the floor: %+v", r)
	}
	if _, ok := by[c]; ok {
		t.Error("a sequence that the restored database does not have was raised")
	}
	if r := by[d]; r.To != 90_000 {
		t.Errorf("a sequence that the restore left above final+margin must not go down: %+v", r)
	}
	n, largest := Summary(got)
	if n != 2 || largest != 14500-8000 {
		t.Errorf("summary %d %d", n, largest)
	}
	if len(Needed(got)) != 2 {
		t.Errorf("needed: %+v", Needed(got))
	}
}

// rd makes a reading of ascending sequences by 1 without limits of their own from their last values.
func rd(m map[Key]int64) Reading {
	out := Reading{}
	for k, v := range m {
		out[k] = Seq{Last: v}
	}
	return out
}

func seq(last, inc, lo, hi int64, cycle bool) Seq {
	return Seq{Last: last, Increment: inc, Min: lo, Max: hi, Cycle: cycle}
}

// M6 of the review: a sequence that counts down is raised downwards, a step other than 1 does not matter, and no sequence is set outside its limits or refused for them.
func TestPlanFollowsTheDirectionAndTheLimitsOfEachSequence(t *testing.T) {
	down := Key{Group: 1, Database: "d", Schema: "public", Name: "down_seq"}
	step := Key{Group: 1, Database: "d", Schema: "public", Name: "step_seq"}
	tight := Key{Group: 1, Database: "d", Schema: "public", Name: "tight_seq"}
	cyc := Key{Group: 1, Database: "d", Schema: "public", Name: "cycle_seq"}
	full := Key{Group: 1, Database: "d", Schema: "public", Name: "full_seq"}
	first := Reading{down: seq(-5000, -1, -1_000_000, -1, false), step: seq(100, 10, 1, 1<<40, false), tight: seq(90, 1, 1, 100, false), cyc: seq(95, 1, 1, 100, true), full: seq(100, 1, 1, 100, false)}
	final := Reading{down: seq(-5100, -1, -1_000_000, -1, false), step: seq(200, 10, 1, 1<<40, false), tight: seq(95, 1, 1, 100, false), cyc: seq(97, 1, 1, 100, true), full: seq(100, 1, 1, 100, false)}
	restored := Reading{down: seq(-5050, -1, -1_000_000, -1, false), step: seq(150, 10, 1, 1<<40, false), tight: seq(92, 1, 1, 100, false), cyc: seq(96, 1, 1, 100, true), full: seq(100, 1, 1, 100, false)}
	by := map[Key]Raise{}
	for _, r := range Plan(first, final, restored) {
		by[r.Key] = r
	}
	// down: used 100, margin 1000: below the final value, not above it
	if r := by[down]; r.To != -5100-1000 || !r.Down || !r.Moves() || r.Short {
		t.Errorf("a sequence that counts down: %+v", r)
	}
	// a step of 10: the margin is in values, the raise is still above the final value
	if r := by[step]; r.To != 200+1000 || !r.Moves() {
		t.Errorf("a sequence that steps by 10: %+v", r)
	}
	// tight: 100 is the limit, the margin does not fit: set to the limit and reported
	if r := by[tight]; r.To != 100 || !r.Short || !r.Moves() {
		t.Errorf("a sequence with less room than the margin: %+v", r)
	}
	if r := by[cyc]; r.To != 100 || !r.Short || !r.Cycle {
		t.Errorf("a cycling sequence with less room: %+v", r)
	}
	// full: at its limit already: nothing to move, and told
	if r := by[full]; r.Moves() || !r.Short {
		t.Errorf("a sequence at its limit: %+v", r)
	}
	if got := len(Shorts(Plan(first, final, restored))); got != 3 {
		t.Errorf("%d sequences told as short", got)
	}
	// no value is outside the limits of the restored sequence
	for k, r := range by {
		s := restored[k]
		if r.To < s.Min || r.To > s.Max {
			t.Errorf("%v was set to %d, outside %d..%d", k, r.To, s.Min, s.Max)
		}
	}
	// no overflow at the ends of the range
	big := Key{Name: "big"}
	one := Plan(Reading{big: {Last: 1}}, Reading{big: {Last: 1<<63 - 10}}, Reading{big: {Last: 1}})
	if len(one) != 1 || one[0].To < one[0].Final {
		t.Errorf("an overflow: %+v", one)
	}
}

// N1 of the re-review: a sequence that handed out nothing when the clients were put out is not raised, and one that was unused at the restore point and used since is.
func TestASequenceThatWasUnusedAtThePointAndUsedSinceIsRaised(t *testing.T) {
	late := Key{Group: 1, Database: "d", Schema: "public", Name: "late_seq"}
	idle := Key{Group: 1, Database: "d", Schema: "public", Name: "idle_seq"}
	first := Reading{late: {Last: 0, NeverCalled: true}, idle: {Last: 0, NeverCalled: true}}
	final := Reading{late: {Last: 4200}, idle: {Last: 0, NeverCalled: true}}
	restored := Reading{late: {Last: 0, NeverCalled: true}, idle: {Last: 0, NeverCalled: true}}
	by := map[Key]Raise{}
	for _, r := range Plan(first, final, restored) {
		by[r.Key] = r
	}
	if r := by[late]; r.To < 4200+MinMargin || !r.Moves() {
		t.Errorf("a sequence used since the point: %+v", r)
	}
	if _, ok := by[idle]; ok {
		t.Error("a sequence that nobody used was raised")
	}
}
