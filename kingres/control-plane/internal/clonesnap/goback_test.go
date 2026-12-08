// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap

import (
	"strings"
	"testing"
	"time"
)

// There is no default method: only the three are valid (C-d, R-P23-1).
func TestOnlyThreeMethodsExist(t *testing.T) {
	for _, m := range []string{"swap", "copy", "copyOpen"} {
		if !ValidGoBackMethod(m) {
			t.Errorf("%q is a method", m)
		}
	}
	for _, m := range []string{"", "Swap", "copy-open", "copyopen", "default", "swap "} {
		if ValidGoBackMethod(m) {
			t.Errorf("%q must not be a method", m)
		}
	}
	if len(GoBackMethods) != 3 || GoBackMethods[0] != GoBackSwap {
		t.Errorf("the methods are shown in the order swap, copy, copyOpen: %v", GoBackMethods)
	}
}

// The settings that only ever change one way (R5): every difference is named, and equal settings differ in nothing.
func TestSettingsDifferences(t *testing.T) {
	base := SettingsOfDatabase{Sharding: true, Buckets: 128, LedgerMode: "off", Extensions: map[string]string{"kingres_shard": "0.11", "plpgsql": "1.0"}}
	same := SettingsOfDatabase{Sharding: true, Buckets: 128, LedgerMode: "off", Extensions: map[string]string{"plpgsql": "1.0", "kingres_shard": "0.11"}}
	if d := SettingsDifferences(base, same); len(d) != 0 {
		t.Fatalf("equal settings differ: %v", d)
	}
	for name, c := range map[string]struct {
		live SettingsOfDatabase
		want string
	}{
		"sharding":      {SettingsOfDatabase{Sharding: false, Buckets: 128, LedgerMode: "off", Extensions: base.Extensions}, "sharding was true and is false"},
		"buckets":       {SettingsOfDatabase{Sharding: true, Buckets: 256, LedgerMode: "off", Extensions: base.Extensions}, "bucket count was 128 and is 256"},
		"ledger mode":   {SettingsOfDatabase{Sharding: true, Buckets: 128, LedgerMode: "optIn", Extensions: base.Extensions}, "ledger mode"},
		"a new version": {SettingsOfDatabase{Sharding: true, Buckets: 128, LedgerMode: "off", Extensions: map[string]string{"kingres_shard": "0.12", "plpgsql": "1.0"}}, "kingres_shard was version 0.11 and is version 0.12"},
		"an extension added": {SettingsOfDatabase{Sharding: true, Buckets: 128, LedgerMode: "off",
			Extensions: map[string]string{"kingres_shard": "0.11", "plpgsql": "1.0", "pg_trgm": "1.6"}}, "extension pg_trgm 1.6 is installed now"},
		"an extension removed": {SettingsOfDatabase{Sharding: true, Buckets: 128, LedgerMode: "off", Extensions: map[string]string{"plpgsql": "1.0"}}, "extension kingres_shard 0.11 was installed and is not now"},
	} {
		d := SettingsDifferences(base, c.live)
		if len(d) == 0 || !strings.Contains(strings.Join(d, ";"), c.want) {
			t.Errorf("%s: %v, want %q", name, d, c.want)
		}
	}
}

// The text of each method says what it does, what it costs and when it takes effect (13.5 item 0); the three differ.
func TestGoBackTexts(t *testing.T) {
	f := GoBackFacts{Snapshot: 7, Bytes: 12345, ClosedSeconds: 9, CopySeconds: 120, At: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	swap, cp, open := GoBackText(GoBackSwap, f), GoBackText(GoBackCopy, f), GoBackText(GoBackCopyOpen, f)
	if !strings.Contains(swap, "#7 becomes the live database and is no longer a snapshot") || !strings.Contains(swap, "nothing is copied") || !strings.Contains(swap, "9 seconds") {
		t.Errorf("swap: %s", swap)
	}
	if !strings.Contains(cp, "the snapshot stays") || !strings.Contains(cp, "12345 bytes") || !strings.Contains(cp, "120 seconds") || !strings.Contains(cp, "2026-12-03T10:00:00Z") {
		t.Errorf("copy: %s", cp)
	}
	for _, want := range []string{"while the database stays in use", "everything written until then is dropped as well", "write out everything in memory twice", "syncApply", "replicas read stale data", "the standbys apply nothing else"} {
		if !strings.Contains(open, want) {
			t.Errorf("copyOpen lacks %q: %s", want, open)
		}
	}
	if GoBackText("", f) != "" || GoBackText("sideways", f) != "" {
		t.Error("a method that does not exist has no text")
	}
}

// The kept state is labelled and never carries a date of the system (C-j); the label stays within the limit.
func TestKeptStateLabel(t *testing.T) {
	if got := KeptStateLabel(""); got != "before going back" {
		t.Errorf("no label: %q", got)
	}
	if got := KeptStateLabel("release"); got != "before going back to release" {
		t.Errorf("a label: %q", got)
	}
	if got := KeptStateLabel(strings.Repeat("x", 200)); len([]rune(got)) != SnapshotMaxLabel {
		t.Errorf("a long label is cut to %d: %d", SnapshotMaxLabel, len([]rune(got)))
	}
}

func TestGoBackRequestAcknowledged(t *testing.T) {
	r := GoBackRequest{Acknowledge: []string{AckLogicalSlotsLeft}}
	if !r.Acknowledged(AckLogicalSlotsLeft) || r.Acknowledged("other") || (GoBackRequest{}).Acknowledged(AckLogicalSlotsLeft) {
		t.Error("Acknowledged")
	}
}

// What is lost lists every piece of 13.5 and names the age.
func TestGoBackLost(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	l := GoBackLost(now.Add(-90*time.Minute), now)
	if len(l) != 6 || !strings.Contains(l[0], "1h30m0s ago") || !strings.Contains(l[0], "does not expire by itself") || !strings.Contains(l[1], "Sequences go back") {
		t.Errorf("lost: %v", l)
	}
}
