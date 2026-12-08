// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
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
	got, err := walSpaceOf(context.Background(), check, "s1", 4<<30, nil, on)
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
	if _, err := walSpaceOf(context.Background(), bad, "s1", 4<<30, nil, on); err == nil || !strings.Contains(err.Error(), "Nothing is mounted") {
		t.Fatalf("%v", err)
	}
	if _, err := walSpaceOf(context.Background(), func(walcheck.Options) walcheck.Result { return walcheck.Result{} }, "s1", 4<<30, nil, on); err == nil {
		t.Fatal("an empty reading is an error")
	}
}

// The switch-on counts the term of the live transfer as the WAL move, the Configuration warning and the disk alert do: it is added to the need of phase 20's formula, once, and the
// term of backup is not in this figure (the callers add it), so the two stay disjoint. A live term that cannot be read is an error.
func TestWalSpaceOfCountsTheLiveTransferTerm(t *testing.T) {
	check := func(walcheck.Options) walcheck.Result {
		return walcheck.Result{MountSource: "/dev/sdb1", FsType: "xfs", FreeBytes: 20 << 30}
	}
	on := []switcher.Local{{ID: 1, Primary: true}, {ID: 2}}
	var asked string
	live := func(_ context.Context, host string) (int64, error) { asked = host; return 3 << 30, nil }
	got, err := walSpaceOf(context.Background(), check, "s1", 4<<30, live, on)
	if err != nil {
		t.Fatal(err)
	}
	if asked != "s1" || got.NeedBytes != 10<<30 { // 7 GiB of the formula + 3 GiB of the live transfers
		t.Fatalf("asked %q, %+v", asked, got)
	}
	failing := func(context.Context, string) (int64, error) { return 0, errors.New("no reading") }
	if _, err := walSpaceOf(context.Background(), check, "s1", 4<<30, failing, on); err == nil || !strings.Contains(err.Error(), "live transfers") {
		t.Fatalf("%v", err)
	}
}
