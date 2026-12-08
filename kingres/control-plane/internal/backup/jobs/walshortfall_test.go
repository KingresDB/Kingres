// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"strings"
	"testing"
)

// The leader judges the readings that the servers gave: only servers with their WAL on the shared device count, the answer is sorted by server and the text names every figure.
func TestWalShortfallsJudgeTheReadingsOfTheServers(t *testing.T) {
	checks := []SwitchCheck{
		{Server: "s3", SharedWALDevice: true, WalDevice: "/dev/sdd1 ext4", WalFreeBytes: 7 << 30, WalNeedBytes: 6 << 30, WalInstances: 2},
		{Server: "s1", SharedWALDevice: true, WalDevice: "/dev/sdb1 xfs", WalFreeBytes: 6 << 30, WalNeedBytes: 6 << 30, WalInstances: 1},
		{Server: "s2", SharedWALDevice: false, WalFreeBytes: 1, WalNeedBytes: 1 << 40, WalInstances: 5},
		{Server: "s4", SharedWALDevice: true, WalFreeBytes: 0, WalNeedBytes: 0, WalInstances: 0}, // a server that could not give the reading: not judged
	}
	got := WalShortfalls(checks, 64)
	if len(got) != 2 || got[0].Server != "s1" || got[1].Server != "s3" {
		t.Fatalf("%+v", got)
	}
	txt := WalShortfallText(got)
	if !strings.Contains(txt, "s1: the WAL device /dev/sdb1 xfs") || !strings.Contains(txt, "s3: the WAL device /dev/sdd1 ext4") || !strings.Contains(txt, "; ") {
		t.Fatal(txt)
	}
	if got := WalShortfalls(checks, 1); len(got) != 1 || got[0].Server != "s1" {
		t.Fatalf("one segment: %+v", got)
	}
}
