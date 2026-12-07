// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package walallowance

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

func TestBytesAndFunc(t *testing.T) {
	if Bytes(64) != 1<<30 || Bytes(0) != 0 || Bytes(-3) != 0 {
		t.Fatalf("%d %d %d", Bytes(64), Bytes(0), Bytes(-3))
	}
	if Func(false, 64) != nil || Func(true, 0) != nil {
		t.Fatal("off or no segments must add nothing")
	}
	f := Func(true, 64)
	if f == nil || f(0) != 1<<30 || f(7) != 1<<30 {
		t.Fatal("one gibibyte for every instance")
	}
}

// The allowance is one input of phase 20's formula: the same need with and without it differs by exactly the allowance of every instance.
func TestTheFuncFeedsTheFormulaOfPhase20(t *testing.T) {
	in := []walcheck.InstanceNeed{{MaxWalSizeBytes: 1 << 30, Standbys: 1}, {MaxWalSizeBytes: 1 << 30}}
	base := walcheck.NeedBytes(in, 4<<30, nil)
	with := walcheck.NeedBytes(in, 4<<30, Func(true, 64))
	if with-base != 2<<30 {
		t.Fatalf("base %d, with %d", base, with)
	}
	if got := walcheck.NeedBytes(in, 4<<30, Func(false, 64)); got != base {
		t.Fatalf("off: %d, want %d", got, base)
	}
}

// TestWalDeviceAllowance (design 9.4a): an instance count that does not fit is refused, and the figures are in the text.
func TestWalDeviceAllowance(t *testing.T) {
	// need without the allowance: 6 GiB; each instance adds 1 GiB
	rs := []Reading{
		{Server: "s1", Device: "/dev/sdb1 xfs", FreeBytes: 10 << 30, NeedBytes: 6 << 30, Instances: 3},
		{Server: "s2", Device: "/dev/sdc1 ext4", FreeBytes: 9 << 30, NeedBytes: 6 << 30, Instances: 3},
		{Server: "s3", Device: "/dev/sdd1 ext4", FreeBytes: 7 << 30, NeedBytes: 6 << 30, Instances: 2},
		{Server: "s4", FreeBytes: 1, NeedBytes: 1 << 40, Instances: 0},
	}
	got := Check(rs, 64)
	if len(got) != 1 || got[0].Server != "s3" {
		t.Fatalf("%+v", got)
	}
	// s1 fits exactly at 9 GiB (10 free); s2 fits exactly (9 free, 9 needed); s3 needs 8 and has 7; s4 has no instance on a shared device
	if got[0].NeedBytes != 8<<30 || got[0].FreeBytes != 7<<30 || got[0].AllowanceBytes != 2<<30 || got[0].Instances != 2 || got[0].Segments != 64 {
		t.Fatalf("%+v", got[0])
	}
	for _, w := range []string{"s3", "/dev/sdd1 ext4", "7516192768", "8589934592", "64 segments for each of 2 instances"} {
		if !strings.Contains(got[0].Text(), w) {
			t.Errorf("the text lacks %q: %s", w, got[0].Text())
		}
	}
	// a smaller allowance lets the same device pass; no segments at all adds nothing
	if got := Check(rs[2:3], 32); len(got) != 0 {
		t.Fatalf("32 segments for 2 instances need 7 GiB: %+v", got)
	}
	if got := Check(rs[2:3], 0); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}
