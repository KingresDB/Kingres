// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import "testing"

const testLimit = 20000000

func explore1(t *testing.T, scen string, mut []int, edit func(c *Cfg)) Result {
	t.Helper()
	c := scenarios()[scen]
	if edit != nil {
		edit(&c)
	}
	if len(mut) > 0 {
		apply(&c, mut)
	}
	return explore(&c, testLimit)
}

// The protocol as designed (with the repairs of this model's findings) is safe on the small
// scenarios; the large ones run with -all.
func TestProtocolSafe(t *testing.T) {
	for _, s := range []string{"core", "ng3", "retention", "quiesce", "switch", "anomaly", "cap", "l3"} {
		r := explore1(t, s, nil, nil)
		if r.Bad || r.Truncated {
			t.Errorf("%s: bad=%v truncated=%v trace=%v", s, r.Bad, r.Truncated, r.Trace)
		}
		if (s == "quiesce" || s == "anomaly") && !r.Ran {
			t.Errorf("%s: the statement can never run", s)
		}
	}
}

// Each mutant of the quick scenarios must be caught by a counterexample.
func TestMutantsCaught(t *testing.T) {
	cases := []struct {
		m    []int
		scen string
	}{
		{[]int{1}, "core"}, {[]int{2}, "core"}, {[]int{3}, "core"}, {[]int{4}, "core"},
		{[]int{5}, "core"}, {[]int{6}, "core"}, {[]int{9}, "core"}, {[]int{13}, "core"},
		{[]int{18}, "l3"}, {[]int{19}, "retention"}, {[]int{20}, "freeze"}, {[]int{21}, "core"},
		{[]int{22}, "switch"}, {[]int{23}, "switch"}, {[]int{25}, "cap"}, {[]int{27}, "retention"},
		{[]int{28}, "recgap"}, {[]int{29}, "cap"}, {[]int{30}, "core"},
		{[]int{7, 4}, "core"},
	}
	for _, c := range cases {
		if r := explore1(t, c.scen, c.m, nil); !r.Bad {
			t.Errorf("mutant %v on %s was not caught", c.m, c.scen)
		}
	}
	// m24: a sticky clock anomaly makes the statement impossible to run
	if r := explore1(t, "anomaly", []int{24}, nil); r.Ran {
		t.Error("m24: the statement can still run")
	}
}

// The findings: the design as written fails; the repair passes (above).
func TestFindingsOfTheDesignAsWritten(t *testing.T) {
	cases := []struct {
		name string
		scen string
		edit func(c *Cfg)
	}{
		{"F1 retention ignores open snapshots", "retention", func(c *Cfg) { c.NoHorizon = true }},
		{"F2 no wait after the group is marked ready", "recgap", func(c *Cfg) { c.NoReadyAge = true }},
		{"F1b retention by the horizon of the row's node only (the text)", "retention", func(c *Cfg) { c.TextHorizon = true }},
		{"F3 ready read only under the snapshot", "cap", func(c *Cfg) { c.NoLiveReady = true }},
		{"F4 pending only from xip, xid at or above xmax", "core", func(c *Cfg) { c.LiteralXip, c.XmaxBlind = true, true }},
	}
	for _, c := range cases {
		if r := explore1(t, c.scen, nil, c.edit); !r.Bad {
			t.Errorf("%s: no fracture found", c.name)
		}
	}
}
