// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCanonicalRoundTrip(t *testing.T) {
	for _, x := range []Tuple{tup("a"), {SecretID: "b", Servers: []string{"h"}, Scheme: "ldap", StartTLS: true, BindDN: "cn=x,dc=y", BaseDN: ""}} {
		c, err := x.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		back, err := ParseCanonical(c)
		if err != nil {
			t.Fatal(err)
		}
		if again, _ := back.Canonical(); again != c {
			t.Fatalf("%q != %q", again, c)
		}
	}
	for _, bad := range []string{"", "x", "3:abc", "99:a", "1:a1:b"} {
		if _, err := ParseCanonical(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// A server that joins fetches both slots from a holder and installs them: the active one first, then the staged one.
func TestExportInstallBothSlots(t *testing.T) {
	holder, fresh := newStore(t), newStore(t)
	_ = holder.Stage(tup("d"), 3, NewPassword("old"))
	_ = holder.Promote("d", 3)
	_ = holder.Stage(tup("d"), 4, NewPassword("new"))
	for _, k := range []string{KindActive, KindStaged} {
		sl, err := holder.Export("d", k)
		if err != nil {
			t.Fatal(err)
		}
		if err := fresh.Install(sl); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		// the same slot again is a no-op
		if err := fresh.Install(sl); err != nil {
			t.Fatalf("%s again: %v", k, err)
		}
	}
	st, _ := fresh.Status("d")
	if st.ActiveGen != 3 || st.StagedGen != 4 {
		t.Fatalf("%+v", st)
	}
	if g, _, p, _ := fresh.Active("d"); g != 3 || p.Reveal() != "old" {
		t.Fatal("the active slot of the new server is not the old password")
	}
	if _, err := holder.Export("d", "other"); err == nil {
		t.Fatal("an unknown slot kind was exported")
	}
	if _, err := holder.Export("nope", KindActive); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

// The install path of the store refuses an older or a rival generation (TestStoreRefusesAnOlderInstall for the fetched slot).
func TestInstallRefusesOlderAndRival(t *testing.T) {
	s := newStore(t)
	_ = s.Stage(tup("d"), 5, NewPassword("a"))
	_ = s.Promote("d", 5)
	for _, g := range []int64{1, 4} {
		if err := s.Install(Slot{Kind: KindActive, Gen: g, Tuple: tup("d"), Password: NewPassword("x")}); !errors.Is(err, ErrOlderGeneration) {
			t.Errorf("generation %d: %v", g, err)
		}
	}
	// a rival of the same generation (another password) is refused; the same slot is not
	if err := s.Install(Slot{Kind: KindActive, Gen: 5, Tuple: tup("d"), Password: NewPassword("rival")}); !errors.Is(err, ErrOlderGeneration) {
		t.Fatalf("a rival: %v", err)
	}
	if err := s.Install(Slot{Kind: KindActive, Gen: 5, Tuple: tup("d"), Password: NewPassword("a")}); err != nil {
		t.Fatalf("the same slot: %v", err)
	}
	// a changed tuple is refused
	other := tup("d")
	other.Servers = []string{"evil.example.org"}
	if err := s.Install(Slot{Kind: KindActive, Gen: 6, Tuple: other, Password: NewPassword("x")}); !errors.Is(err, ErrTupleChange) {
		t.Fatalf("%v", err)
	}
	// the installed active slot replaces a staged slot that it supersedes
	_ = s.Stage(tup("d"), 6, NewPassword("six"))
	if err := s.Install(Slot{Kind: KindActive, Gen: 6, Tuple: tup("d"), Password: NewPassword("six")}); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Status("d"); st.ActiveGen != 6 || st.StagedGen != 0 {
		t.Fatalf("%+v", st)
	}
	// a deleted secret is not brought back by an old slot
	_ = s.Delete("d", 0)
	if err := s.Install(Slot{Kind: KindActive, Gen: 6, Tuple: tup("d"), Password: NewPassword("six")}); !errors.Is(err, ErrTombstoned) {
		t.Fatalf("%v", err)
	}
}

func TestStageTheSameWriteTwiceIsNotARival(t *testing.T) {
	s := newStore(t)
	if err := s.Stage(tup("d"), 1, NewPassword("a")); err != nil {
		t.Fatal(err)
	}
	if err := s.Stage(tup("d"), 1, NewPassword("a")); err != nil {
		t.Fatalf("a repeated step: %v", err)
	}
	if err := s.Stage(tup("d"), 1, NewPassword("b")); !errors.Is(err, ErrOlderGeneration) {
		t.Fatalf("a rival of the same generation: %v", err)
	}
}

// An unreadable file is moved aside to a name that the cleanup removes, and a fetch can then take its place.
func TestMoveAsideThenFetchAgain(t *testing.T) {
	holder, s := newStore(t), newStore(t)
	_ = holder.Stage(tup("d"), 2, NewPassword("pw"))
	_ = holder.Promote("d", 2)
	_ = s.Stage(tup("d"), 1, NewPassword("pw0"))
	_ = s.Promote("d", 1)
	// damage the active file
	p := filepath.Join(s.dir, "d.active.sealed")
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Status("d"); st.ActiveGen != -1 {
		t.Fatalf("an unreadable file must be reported: %+v", st)
	}
	if err := s.MoveAside("d"); err != nil {
		t.Fatal(err)
	}
	sl, _ := holder.Export("d", KindActive)
	if err := s.Install(sl); err != nil {
		t.Fatal(err)
	}
	if g, _, pw, err := s.Active("d"); err != nil || g != 2 || pw.Reveal() != "pw" {
		t.Fatalf("%d %v", g, err)
	}
	count := func() int {
		n := 0
		ents, _ := os.ReadDir(s.dir)
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".aside") {
				n++
			}
		}
		return n
	}
	if count() != 1 {
		t.Fatalf("the moved file must have an .aside name: %d", count())
	}
	// the sweep of the temp files never removes it (a lost key may come back); a delete of the id does (M3)
	if err := s.RemoveStaleTemps(); err != nil {
		t.Fatal(err)
	}
	if count() != 1 {
		t.Fatal("the sweep of the temp files removed a file that was moved aside")
	}
	if err := s.Delete("d", 9); err != nil {
		t.Fatal(err)
	}
	if count() != 0 {
		t.Fatal("a delete left the aside copy of its id")
	}
	if err := s.Stage(tup("d"), 10, NewPassword("again")); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote("d", 10); err != nil {
		t.Fatal(err)
	}
	if ids := s.IDs(); len(ids) != 1 || ids[0] != "d" {
		t.Fatalf("%v", ids)
	}
}

// A key that comes back after a start moved the files aside opens them again: they are restored; a fresh key does not restore what it cannot open, and a place that is
// taken is never overwritten.
func TestRestoreAsideWhenTheKeyComesBack(t *testing.T) {
	s := newStore(t)
	if err := s.Stage(tup("d"), 1, NewPassword("pw")); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote("d", 1); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(s.dir, keyFile)
	key, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if !s.KeyLost() {
		t.Fatal("the key is gone beside a sealed file: lost")
	}
	if err := s.MoveAside(""); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RestoreAside(); n != 0 || err != nil {
		t.Fatalf("with no key nothing is restored: %d %v", n, err)
	}
	if err := os.WriteFile(keyPath, key, 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RestoreAside(); n != 1 || err != nil {
		t.Fatalf("restored %d %v", n, err)
	}
	if g, _, pw, err := s.Active("d"); err != nil || g != 1 || pw.Reveal() != "pw" {
		t.Fatalf("%d %v", g, err)
	}
	if n, _ := s.RestoreAside(); n != 0 {
		t.Fatalf("nothing is left to restore: %d", n)
	}
}

// A new key never takes an old file back, and a pushed copy is not replaced.
func TestRestoreAsideLeavesWhatTheKeyCannotOpen(t *testing.T) {
	s := newStore(t)
	_ = s.Stage(tup("d"), 1, NewPassword("old"))
	_ = s.Promote("d", 1)
	keyPath := filepath.Join(s.dir, keyFile)
	_ = os.Remove(keyPath)
	if err := s.MoveAside(""); err != nil {
		t.Fatal(err)
	}
	// a new key and a pushed copy
	if err := s.Install(Slot{Kind: KindActive, Gen: 2, Tuple: tup("d"), Password: NewPassword("new")}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RestoreAside(); n != 0 || err != nil {
		t.Fatalf("restored %d %v", n, err)
	}
	if g, _, pw, err := s.Active("d"); err != nil || g != 2 || pw.Reveal() != "new" {
		t.Fatalf("%d %v", g, err)
	}
}

// An aside copy that a tombstone known here covers is not restored.
func TestRestoreAsideSkipsATombstonedSecret(t *testing.T) {
	s := newStore(t)
	if err := s.Stage(tup("d"), 1, NewPassword("pw")); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote("d", 1); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(s.dir, keyFile)
	key, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(keyPath)
	if err := s.MoveAside(""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, key, 0o600); err != nil {
		t.Fatal(err)
	}
	// the delete reached this server meanwhile: its tombstone is above the generation of the aside copy
	if err := os.WriteFile(s.path("d", "tombstone"), []byte(`{"gen":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RestoreAside(); n != 0 || err != nil {
		t.Fatalf("a tombstoned secret was restored: %d %v", n, err)
	}
	if _, _, _, err := s.Active("d"); err == nil {
		t.Fatal("the deleted secret is active again")
	}
}
