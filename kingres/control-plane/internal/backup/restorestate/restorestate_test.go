// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restorestate

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestMarkerScopes(t *testing.T) {
	g := Marker{RestoreID: 3, Scope: ScopeGroup, GroupID: 2}
	c := Marker{RestoreID: 3, Scope: ScopeCluster}
	if !g.Holds(2) || g.Holds(1) {
		t.Fatal("a group scope holds its own group only: a failover of any other group goes on")
	}
	if !c.Holds(0) || !c.Holds(7) {
		t.Fatal("a cluster scope holds every group")
	}
}

func TestMarkerLifecycle(t *testing.T) {
	d := t.TempDir()
	if HoldsGroup(d, 1) {
		t.Fatal("no marker, no fence")
	}
	if err := WriteMarker(d, Marker{RestoreID: 5, Scope: ScopeGroup, GroupID: 1}); err != nil {
		t.Fatal(err)
	}
	if !HoldsGroup(d, 1) || HoldsGroup(d, 2) {
		t.Fatal("the marker holds group 1 only")
	}
	if err := WriteMarker(d, Marker{RestoreID: 5, Scope: ScopeGroup, GroupID: 1}); err != nil {
		t.Fatalf("the same restore writes its marker again: %v", err)
	}
	if err := WriteMarker(d, Marker{RestoreID: 6, Scope: ScopeCluster}); !errors.Is(err, ErrOtherRestore) {
		t.Fatalf("a second restore must not take the server: %v", err)
	}
	if err := RemoveMarker(d, 6); !errors.Is(err, ErrOtherRestore) {
		t.Fatalf("a restore removes only its own marker: %v", err)
	}
	if !HoldsGroup(d, 1) {
		t.Fatal("the marker of another restore was removed")
	}
	if err := RemoveMarker(d, 5); err != nil {
		t.Fatal(err)
	}
	if HoldsGroup(d, 1) {
		t.Fatal("the fence did not end")
	}
	if err := RemoveMarker(d, 5); err != nil {
		t.Fatalf("an absent marker is not an error: %v", err)
	}
}

func TestADamagedMarkerFencesEveryGroup(t *testing.T) {
	d := t.TempDir()
	if err := os.MkdirAll(dir(d), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(MarkerPath(d), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HoldsGroup(d, 9) {
		t.Fatal("a marker that cannot be read must hold every group (a fence that a damaged file removes is no fence)")
	}
	if err := RemoveMarker(d, 1); err != nil {
		t.Fatalf("the restore that ends removes a broken marker of its server: %v", err)
	}
	if HoldsGroup(d, 9) {
		t.Fatal("the broken marker stayed")
	}
}

func TestJournalSequenceAndMirror(t *testing.T) {
	d, e := t.TempDir(), t.TempDir()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	j := &Journal{RestoreID: 8, Kind: "instance", Executor: "s1"}
	j.Mark("stop", "", now)
	if err := WriteJournal(d, j, now); err != nil {
		t.Fatal(err)
	}
	j.Mark("restore", "backup X", now)
	j.MarkPromoted(4)
	j.MarkPromoted(4)
	if err := WriteJournal(d, j, now); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadJournal(d)
	if err != nil || !ok || got.Seq != 2 || !got.Done("restore") || !got.IsPromoted(4) || len(got.Promoted) != 1 {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	if err := StoreMirror(e, got); err != nil {
		t.Fatal(err)
	}
	older := got
	older.Seq = 1
	if err := StoreMirror(e, older); !errors.Is(err, ErrOlderJournal) {
		t.Fatalf("a mirror never replaces a newer journal: %v", err)
	}
	other := got
	other.RestoreID = 9
	if err := StoreMirror(e, other); !errors.Is(err, ErrOtherRestore) {
		t.Fatalf("a mirror of another restore is refused: %v", err)
	}
	if err := RemoveJournal(e, 9); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ReadJournal(e); !ok {
		t.Fatal("the journal of another restore was removed")
	}
	if err := RemoveJournal(e, 8); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ReadJournal(e); ok {
		t.Fatal("the journal stayed")
	}
}

func TestMarkerValidation(t *testing.T) {
	for _, m := range []Marker{{Scope: ScopeCluster}, {RestoreID: 1, Scope: "all"}, {RestoreID: 1, Scope: ScopeGroup, GroupID: -1}} {
		if m.Validate() == nil {
			t.Fatalf("%+v accepted", m)
		}
	}
}
