// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/switcher"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// The reading of the shared WAL device: the formula of phase 20 for the instances on it (max_wal_size for each, one slot of a standby for a primary, one max_wal_size of margin),
// without the allowance of backup, and the room left. A root that cannot be read is an error with the text of the first finding.
func TestWalSpaceOfReadsTheDeviceAndTheNeed(t *testing.T) {
	check := func(o walcheck.Options) walcheck.Result {
		if o.Path != walcheck.Root || o.ServerID != "s1" {
			t.Errorf("options %+v", o)
		}
		return walcheck.Result{MountSource: "/dev/sdb1", FsType: "xfs", FreeBytes: 20 << 30}
	}
	on := []switcher.Local{{ID: 1, Primary: true}, {ID: 2}}
	got, err := walSpaceOf(check, "s1", 4<<30, on)
	if err != nil {
		t.Fatal(err)
	}
	// 1 GiB + 4 GiB (the slot of the standby of the primary) + 1 GiB, plus one max_wal_size of margin
	if got.NeedBytes != 7<<30 || got.FreeBytes != 20<<30 || got.Device != "/dev/sdb1 xfs" {
		t.Fatalf("%+v", got)
	}
	bad := func(walcheck.Options) walcheck.Result {
		return walcheck.Result{Findings: []walcheck.Finding{{Code: walcheck.NotAMountPoint, Severity: "error", Text: "Nothing is mounted at /var/lib/kingres-wal."}}}
	}
	if _, err := walSpaceOf(bad, "s1", 4<<30, on); err == nil || !strings.Contains(err.Error(), "Nothing is mounted") {
		t.Fatalf("%v", err)
	}
	if _, err := walSpaceOf(func(walcheck.Options) walcheck.Result { return walcheck.Result{} }, "s1", 4<<30, on); err == nil {
		t.Fatal("an empty reading is an error")
	}
}
