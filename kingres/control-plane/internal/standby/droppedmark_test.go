// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import "testing"

// The mark of a lost slot is taken back for the generation it was made for and older ones, and is kept (and survives a restart) for a newer one.
func TestTheMarkOfALostSlotCanBeTakenBack(t *testing.T) {
	dir := t.TempDir()
	l, err := openLocalState(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := Entry{ID: 5, Group: 1, Generation: 2}
	if err := l.markDropped(e); err != nil {
		t.Fatal(err)
	}
	if err := l.clearDropped(Entry{ID: 5, Group: 1, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.snapshot().Dropped[5]; !ok {
		t.Fatal("a standby of an older generation took back the mark of a newer one")
	}
	if err := l.clearDropped(Entry{ID: 6, Group: 1, Generation: 2}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.snapshot().Dropped[5]; !ok {
		t.Fatal("the mark of another standby was taken back")
	}
	if err := l.clearDropped(e); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.snapshot().Dropped[5]; ok {
		t.Fatal("the mark is still there")
	}
	l2, err := openLocalState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := l2.snapshot().Dropped[5]; ok {
		t.Fatal("the mark came back after a restart")
	}
	// A mark that is not there is not an error, and a later loss is marked again.
	if err := l2.clearDropped(e); err != nil {
		t.Fatal(err)
	}
	if err := l2.markDropped(e); err != nil {
		t.Fatal(err)
	}
	if g := l2.snapshot().Dropped[5]; g != 2 {
		t.Fatalf("dropped generation %d", g)
	}
}
