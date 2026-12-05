// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The sweep of the leftovers removes only what is old enough: a backup that something wrote to a moment ago is being written, and a complete backup is never touched.
func TestTheSweepOfLeftoversSparesWhatIsStillBeingWritten(t *testing.T) {
	ctx := context.Background()
	s := NewMemStore()
	l := Lineage{GroupID: 2, SystemIdentifier: "77"}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	put := func(label, rel string, at time.Time) {
		s.Now = func() time.Time { return at }
		if _, err := s.Put(ctx, BackupDataKey(l, label, rel), strings.NewReader("x"), PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	old, young, mixed, kept := "20261201T000001Z-F", "20261201T110000Z-F", "20261201T000002Z-F", "20261201T000003Z-F"
	put(old, "base/1/1", now.Add(-5*time.Hour))
	put(young, "base/1/1", now.Add(-time.Minute))
	// one old file and a new one: the newest object decides, because the writer is still there
	put(mixed, "base/1/1", now.Add(-5*time.Hour))
	put(mixed, "base/1/2", now.Add(-time.Minute))
	put(kept, "base/1/1", now.Add(-5*time.Hour))
	rec := BackupRecord{Lineage: l, Label: "20261201T000004Z-F", Kind: KindFull, PGMajor: 18, WALRanges: []WALRange{{1, "0/2000028", "0/2000100"}}, Files: 1}
	put(rec.Label, "backup_label", now.Add(-9*time.Hour))
	if err := WriteBackupComplete(ctx, s, rec); err != nil {
		t.Fatal(err)
	}

	removed, tooYoung, err := SweepIncompleteBefore(ctx, s, l, map[string]bool{kept: true}, now.Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != old {
		t.Fatalf("removed %v, want only %s", removed, old)
	}
	if len(tooYoung) != 2 {
		t.Fatalf("left because young: %v", tooYoung)
	}
	for _, label := range []string{young, mixed, kept} {
		if o, _ := s.List(ctx, strings.TrimSuffix(BackupPrefix(l, label), "/")); len(o) == 0 {
			t.Errorf("%s was swept", label)
		}
	}
	if o, _ := s.List(ctx, strings.TrimSuffix(BackupPrefix(l, old), "/")); len(o) != 0 {
		t.Errorf("the old leftover is still there: %v", o)
	}
	if _, err := ReadBackup(ctx, s, l, rec.Label); err != nil {
		t.Fatalf("a complete backup was damaged: %v", err)
	}
	// a second pass later takes what became old
	removed, _, err = SweepIncompleteBefore(ctx, s, l, map[string]bool{kept: true}, now.Add(time.Hour))
	if err != nil || len(removed) != 2 {
		t.Fatalf("%v %v", removed, err)
	}
}
