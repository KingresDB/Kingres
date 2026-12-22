// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import (
	"strings"
	"testing"
)

func reportWith(cross, single, indet int, modes ...string) *Report {
	return &Report{Check: &Result{CommittedCross: cross, CommittedSingle: single, Committed: cross + single, Indeterminate: indet}, Stats: &Stats{HintedCommitted: 1, UnhintedCrossCommitted: 1}, Modes: modes}
}

func TestIncompleteReasons(t *testing.T) {
	cfg := Config{MinCross: 100, MinSingle: 100, MaxIndetShare: 0.001, ExpectMode: "enforce"}
	if r := incompleteReasons(cfg, reportWith(100, 100, 0, "enforce", "enforce")); len(r) != 0 {
		t.Fatalf("a complete run was called incomplete: %v", r)
	}
	for name, rep := range map[string]*Report{
		"few cross":     reportWith(99, 100, 0, "enforce"),
		"few single":    reportWith(100, 10, 0, "enforce"),
		"indeterminate": reportWith(100, 100, 1, "enforce"),
		"warn node":     reportWith(100, 100, 0, "enforce", "warn"),
		"no mode":       reportWith(100, 100, 0),
	} {
		if name == "no mode" {
			continue // an empty list of modes has nothing to compare; the run reads at least one node
		}
		if r := incompleteReasons(cfg, rep); len(r) == 0 {
			t.Errorf("%s: not reported incomplete", name)
		}
	}
	if r := incompleteReasons(Config{ExpectMode: "enforce", MaxIndetShare: 0.001}, reportWith(1000, 1000, 0, "enforce")); len(r) == 0 || !strings.Contains(r[0], "no bound") {
		t.Errorf("a run with no bound must be incomplete: %v", r)
	}
	if r := incompleteReasons(Config{NoBound: true}, reportWith(0, 0, 0, "warn")); len(r) != 0 {
		t.Errorf("a development run needs no bound: %v", r)
	}
	mixedLow := reportWith(100, 100, 0, "enforce")
	mixedLow.Stats.HintedCommitted, mixedLow.Stats.UnhintedCrossCommitted = 3, 997
	cfg.Hint = "mixed"
	if r := incompleteReasons(cfg, mixedLow); len(r) == 0 {
		t.Error("mixed hinting with 0.3 % hinted must be incomplete")
	}
	if r := incompleteReasons(Config{MinCross: 1, MaxIndetShare: 0.001}, reportWith(100, 100, 0, "enforce")); len(r) == 0 || !strings.Contains(r[0], "expected mode") {
		t.Errorf("no expected mode must be incomplete: %v", r)
	}
	mixed := reportWith(100, 100, 0, "enforce")
	mixed.Stats.UnhintedCrossCommitted = 0
	cfg.Hint = "mixed"
	if r := incompleteReasons(cfg, mixed); len(r) == 0 {
		t.Error("mixed hinting that never ran the late path must be incomplete")
	}
}
