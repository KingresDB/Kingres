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
	first := Reading{a: 9000, b: 100, d: 50}
	final := Reading{a: 9500, b: 100, c: 7, d: 60}
	restored := Reading{a: 8000, b: 100, d: 90_000}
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
