// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer_test

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

func TestWALAllowanceTerm(t *testing.T) {
	const gib = int64(1) << 30
	f := livetransfer.WALAllowance(20*gib, []int{7, 8, 9}, map[int]int{7: 3, 9: 1, 42: 5})
	for i, want := range []int64{60 * gib, 0, 20 * gib} {
		if got := f(i); got != want {
			t.Errorf("instance at %d: %d, want %d", i, got, want)
		}
	}
	if f(-1) != 0 || f(3) != 0 {
		t.Error("a position outside the list must have no term")
	}
	if livetransfer.WALAllowance(0, []int{7}, map[int]int{7: 3})(0) != 0 {
		t.Error("no cap, no term")
	}
}

func TestWALAllowanceEntersTheNeed(t *testing.T) {
	const gib = int64(1) << 30
	in := []walcheck.InstanceNeed{{MaxWalSizeBytes: gib}, {MaxWalSizeBytes: gib}}
	base := walcheck.NeedBytes(in, 0, nil)
	f := livetransfer.WALAllowance(20*gib, []int{7, 8}, map[int]int{8: 2})
	if got := walcheck.NeedBytes(in, 0, f); got != base+40*gib {
		t.Errorf("need %d, want %d", got, base+40*gib)
	}
	sum := walcheck.SumAllowances(nil, f, func(int) int64 { return gib })
	if got := walcheck.NeedBytes(in, 0, sum); got != base+40*gib+2*gib {
		t.Errorf("summed need %d, want %d", got, base+42*gib)
	}
	if walcheck.SumAllowances(nil, nil) != nil {
		t.Error("no term at all must be nil")
	}
}
