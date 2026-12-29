// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgmodel

import "testing"

// The unmutated model has no counterexample on the library, and a few mutants that need only the library are killed.
func TestLibraryClean(t *testing.T) {
	cfg := Explore{MaxStates: 100000, Workers: 1, Crash: true}
	for _, sc := range Library() {
		o := Explore1(sc, 0, cfg)
		if o.Violation != nil || o.Truncated || o.Stuck > 0 {
			t.Fatalf("scenario %q: violation=%v truncated=%v stuck=%d", sc.Name, o.Violation != nil, o.Truncated, o.Stuck)
		}
	}
}

func TestLibraryKillsMutants(t *testing.T) {
	cfg := Explore{MaxStates: 100000, Workers: 1, Crash: true}
	for _, m := range []int{M1NoLateCheck, M3ReadOnlyNotGated, M11BumpNotAWrite, M12SecondSession, M16FailedGateCaught} {
		killed := false
		for _, sc := range Library() {
			if Explore1(sc, m, cfg).Violation != nil {
				killed = true
				break
			}
		}
		if !killed {
			t.Errorf("mutant %d (%s) survived the library", m, MutantNames[m])
		}
	}
}

// The unmutated model is also clean on random scenarios (all flag mixes, two and three groups), where a caught failure dooms the transaction.
func TestUnmutatedRandomClean(t *testing.T) {
	cfg := Explore{MaxStates: 4000000, Workers: 1, Crash: true}
	for _, sc := range UnmutatedRandom(2) {
		o := Explore1(sc, 0, cfg)
		if o.Violation != nil || o.Truncated || o.Stuck > 0 {
			t.Fatalf("scenario %q: violation=%v truncated=%v stuck=%d", sc.Name, o.Violation != nil, o.Truncated, o.Stuck)
		}
	}
}
