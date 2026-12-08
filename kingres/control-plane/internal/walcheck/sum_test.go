// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package walcheck

import "testing"

// The terms of the features that keep WAL are added, never replaced; nil terms add nothing.
func TestSumAllowancesAddsTheTerms(t *testing.T) {
	if SumAllowances() != nil || SumAllowances(nil, nil) != nil {
		t.Fatal("no term: nil")
	}
	one := func(int) int64 { return 5 }
	if got := SumAllowances(nil, one, nil); got == nil || got(0) != 5 {
		t.Fatal("a single term")
	}
	two := func(i int) int64 { return int64(i) * 10 }
	s := SumAllowances(one, two)
	if s(0) != 5 || s(3) != 35 {
		t.Fatalf("%d %d", s(0), s(3))
	}
	in := []InstanceNeed{{MaxWalSizeBytes: 1}, {MaxWalSizeBytes: 1}}
	if got, want := NeedBytes(in, 0, s), NeedBytes(in, 0, nil)+5+15; got != want {
		t.Fatalf("%d want %d", got, want)
	}
}
