// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

const origin = "o.example/a"

func state(size uint64) *witness.State {
	return &witness.State{Origin: origin, Size: size, Root: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", CosignedAt: 5, Epoch: 1}
}

func TestPutAndReopen(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(state(7)); err != nil {
		t.Fatal(err)
	}
	if s.Get(origin).Size != 7 {
		t.Fatal("not visible")
	}
	s2, err := Open(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if g := s2.Get(origin); g == nil || g.Size != 7 {
		t.Fatalf("%+v", g)
	}
	if o, ok := s2.OriginOf(witness.OriginHash(origin)); !ok || o != origin {
		t.Fatal("origin hash")
	}
	// a copy is returned: changing it does not change the store
	g := s2.Get(origin)
	g.Size = 99
	if s2.Get(origin).Size != 7 {
		t.Fatal("Get returned the stored object")
	}
}

func TestLeftoverTemporaryFilesAreRemovedAndTheOldStateStands(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, 1<<20)
	s.Put(state(7))
	os.WriteFile(filepath.Join(dir, tmpPrefix+"123"), []byte("{half"), 0o600)
	s2, err := Open(dir, 1<<20)
	if err != nil || s2.Get(origin).Size != 7 {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, tmpPrefix+"123")); err == nil {
		t.Fatal("temporary file kept")
	}
}

func TestDamagedStateStopsTheStart(t *testing.T) {
	good := `{"origin":"o.example/a","size":7,"root":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","cosignedAt":5,"epoch":1}`
	for name, content := range map[string]string{
		"not json":       "{{{",
		"truncated":      good[:40],
		"unknown member": strings.Replace(good, `"epoch":1`, `"epoch":1,"x":1`, 1),
		"bad root":       strings.Replace(good, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "AAAA", 1),
		"other origin":   strings.Replace(good, "o.example/a", "o.example/b", 1),
		"trailing":       good + good,
		"empty":          "",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, fileName(origin)), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Open(dir, 1<<20)
		if !errors.Is(err, ErrDamaged) || !strings.Contains(err.Error(), "refuses to start") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// and the good one opens
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, fileName(origin)), []byte(good), 0o600)
	if _, err := Open(dir, 1<<20); err != nil {
		t.Fatal(err)
	}
}

func TestEvidenceRotates(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, 600)
	for i := 0; i < 6; i++ {
		if err := s.AppendEvidence(Evidence{Time: time.Unix(1, 0), Kind: "closed-log", Origin: origin, Reason: strings.Repeat("r", 100), Note: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := os.Stat(filepath.Join(dir, evidenceName))
	b, err := os.Stat(filepath.Join(dir, evidenceName+".1"))
	if err != nil || a.Size() > 600 || b.Size() > 600 {
		t.Fatalf("%v %v %v", a, b, err)
	}
}

// M3: evidence of a fork is never rotated away, however much other evidence follows.
func TestForkEvidenceIsNotRotatedAway(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, 600)
	if err := s.AppendEvidence(Evidence{Time: time.Unix(1, 0), Kind: "fork", Origin: origin, Reason: "the first fork", Note: "x"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if err := s.AppendEvidence(Evidence{Time: time.Unix(1, 0), Kind: "closed-log", Origin: origin, Reason: strings.Repeat("r", 100), Note: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, forkEvidenceName))
	if err != nil || !strings.Contains(string(b), "the first fork") {
		t.Fatalf("%q %v", b, err)
	}
}
