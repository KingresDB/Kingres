// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"context"
	"strings"
	"testing"
)

const gib = int64(1) << 30

func walSnapshot(maxWal, keep string, servers ...srv) *snapshot {
	sn := &snapshot{states: map[string]*StateResponse{}, servers: servers}
	for _, s := range servers {
		sn.states[s.ID] = &StateResponse{Settings: []Setting{
			{Name: "max_wal_size", Setting: maxWal, Unit: "MB"},
			{Name: "wal_keep_size", Setting: keep, Unit: "MB"},
		}}
	}
	return sn
}

func TestAPushThatMakesTheWalDeviceTooSmallIsAWarning(t *testing.T) {
	a, b, c := srv{ID: "a", Group: "g1"}, srv{ID: "b", Group: "g2"}, srv{ID: "c", Group: "g3"}
	sn := walSnapshot("1024", "0", a, b, c)
	facts := map[string]WalDeviceFacts{
		"a": {FreeBytes: 20 * gib, Instances: 2, Standbys: 1}, // roomy
		"b": {FreeBytes: 3 * gib, Instances: 2, Standbys: 1},  // small
		"c": {FreeBytes: 1 * gib, Instances: 1},               // small too
	}
	read := func(_ context.Context, s string) (WalDeviceFacts, bool) { f, ok := facts[s]; return f, ok }
	set := func(name, v string) []change { return []change{{Name: name, Level: LevelCluster, Value: &v}} }
	run := func(cs []change, r WalDeviceReader) []string {
		var out []string
		for _, w := range walDeviceWarnings(context.Background(), r, nil, sn, applyToValues(nil, cs), cs, identityOf(cs)) {
			out = append(out, w.Code+"|"+w.Message)
		}
		return out
	}
	got := run(set("max_wal_size", "2048"), read)
	if len(got) != 1 || !strings.HasPrefix(got[0], WarnWalDeviceTooSmall) || !strings.Contains(got[0], "server b") || !strings.Contains(got[0], "same holds on c") {
		t.Fatalf("a small device: %v", got)
	}
	// the figure is the one of the setup: 2 instances x 2 GiB, one slot of 4 GiB, and one max_wal_size of margin = 10 GiB for server b
	if !strings.Contains(got[0], "would need 10240 MiB") {
		t.Fatalf("the figure: %v", got)
	}
	// a parameter that is not about the WAL, a server without a WAL root and no reader give no warning
	if got := run(set("work_mem", "4096"), read); len(got) != 0 {
		t.Fatalf("another parameter: %v", got)
	}
	if got := run(set("max_wal_size", "2048"), nil); len(got) != 0 {
		t.Fatalf("no reader: %v", got)
	}
	none := func(context.Context, string) (WalDeviceFacts, bool) { return WalDeviceFacts{}, false }
	if got := run(set("wal_keep_size", "100000"), none); len(got) != 0 {
		t.Fatalf("no WAL root: %v", got)
	}
	// a smaller value that fits is no warning
	if got := run(set("max_wal_size", "128"), func(_ context.Context, s string) (WalDeviceFacts, bool) {
		return WalDeviceFacts{FreeBytes: 40 * gib, Instances: 2, Standbys: 1}, true
	}); len(got) != 0 {
		t.Fatalf("a device that is large enough: %v", got)
	}
}

// The allowance of the features that keep WAL (backup) is in the figure of the warning: a device that fits the values alone is too small with it, and the text says so.
func TestTheWarningCountsTheAllowanceOfOtherFeatures(t *testing.T) {
	a := srv{ID: "a", Group: "g1"}
	sn := walSnapshot("1024", "0", a)
	// 2 instances x 1 GiB, one slot of 4 GiB (one standby), one GiB of margin = 7 GiB
	read := func(context.Context, string) (WalDeviceFacts, bool) {
		return WalDeviceFacts{FreeBytes: 8 * gib, Instances: 2, Standbys: 1}, true
	}
	v := "1024"
	cs := []change{{Name: "max_wal_size", Level: LevelCluster, Value: &v}}
	count := func(al func(int) int64) int {
		return len(walDeviceWarnings(context.Background(), read, al, sn, applyToValues(nil, cs), cs, identityOf(cs)))
	}
	if count(nil) != 0 {
		t.Fatal("8 GiB hold 7 GiB")
	}
	if count(func(int) int64 { return 1 << 30 }) != 1 {
		t.Fatal("with 1 GiB for each of 2 instances the need is 9 GiB")
	}
}

// The WAL that live transfers may hold (phase 24) is part of the need, as at the setup: a device that fits without it can be too small with it.
func TestTheAllowanceOfOtherFeaturesIsPartOfTheWarning(t *testing.T) {
	a := srv{ID: "a", Group: "g1"}
	sn := walSnapshot("1024", "0", a)
	v := "2048"
	cs := []change{{Name: "max_wal_size", Level: LevelCluster, Value: &v}}
	warn := func(extra int64) int {
		read := func(context.Context, string) (WalDeviceFacts, bool) {
			return WalDeviceFacts{FreeBytes: 20 * gib, Instances: 2, Standbys: 1, AllowanceBytes: extra}, true
		}
		return len(walDeviceWarnings(context.Background(), read, nil, sn, applyToValues(nil, cs), cs, identityOf(cs)))
	}
	if warn(0) != 0 || warn(9*gib) != 0 {
		t.Error("10 GiB of need and up to 10 GiB more fit a device of 20 GiB")
	}
	if warn(11*gib) != 1 {
		t.Error("the slots of the transfers make the device too small: a warning")
	}
}
