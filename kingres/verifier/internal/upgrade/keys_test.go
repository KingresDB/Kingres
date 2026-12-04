// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/testdir"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T) (*KeyStore, string) {
	t.Helper()
	dir := testdir.New(t)
	ship := filepath.Join(dir, "shipped")
	if err := os.MkdirAll(ship, 0o755); err != nil {
		t.Fatal(err)
	}
	s := &KeyStore{ShippedDir: ship, AddedDir: filepath.Join(dir, "keys"), SeenDir: filepath.Join(dir, "seen"), CheckOwner: func(fs.FileInfo) error { return nil },
		Now: func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }}
	return s, ship
}

func putShippedKey(t *testing.T, ship string, seed byte) string {
	t.Helper()
	fp := fpOf(t, testPriv(seed))
	if err := os.WriteFile(filepath.Join(ship, fp+".key"), []byte(vkey(testPriv(seed))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return fp
}

func TestKeySetLoadsShippedKeys(t *testing.T) {
	s, ship := newStore(t)
	fp := putShippedKey(t, ship, 1)
	keys, err := s.Load()
	if err != nil || len(keys) != 1 || keys[0].Fingerprint != fp || keys[0].Source != SourceShipped || keys[0].Retired {
		t.Fatalf("%+v %v", keys, err)
	}
	trusted, err := s.Trusted()
	if err != nil || len(trusted) != 1 {
		t.Fatal(trusted, err)
	}
}

func TestEmptyKeySetTrustsNothing(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.Trusted(); err == nil {
		t.Fatal("an empty set is trusted")
	}
}

func TestKeyFilesAreChecked(t *testing.T) {
	cases := map[string]func(t *testing.T, ship string){
		"the name is not the fingerprint": func(t *testing.T, ship string) {
			os.WriteFile(filepath.Join(ship, strings.Repeat("a", 64)+".key"), []byte(vkey(testPriv(1))+"\n"), 0o644)
		},
		"two lines": func(t *testing.T, ship string) {
			os.WriteFile(filepath.Join(ship, fpOf(t, testPriv(1))+".key"), []byte(vkey(testPriv(1))+"\nsecond\n"), 0o644)
		},
		"not a key": func(t *testing.T, ship string) {
			os.WriteFile(filepath.Join(ship, strings.Repeat("b", 64)+".key"), []byte("kingres-verify-release+00000000+AAAA\n"), 0o644)
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			s, ship := newStore(t)
			mk(t, ship)
			if _, err := s.Load(); !errors.Is(err, ErrKeyFile) {
				t.Fatalf("err %v", err)
			}
		})
	}
}

func TestKeyOwnerIsChecked(t *testing.T) {
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	s.CheckOwner = func(fi fs.FileInfo) error { return errors.New("owned by another user") }
	if _, err := s.Load(); !errors.Is(err, ErrKeyFile) {
		t.Fatalf("err %v", err)
	}
}

func TestSmallOrderKeyIsRefused(t *testing.T) {
	// the identity point: a signature under it proves nothing
	id := make([]byte, 32)
	id[0] = 1
	ks := "kingres-verify-release+00000000+" + b64(append([]byte{1}, id...))
	if _, err := ParseKeyString(ks); !errors.Is(err, ErrKeyInvalid) {
		t.Fatalf("err %v", err)
	}
	// a bare base64 key is not accepted either: the helper takes the full key string
	if _, err := ParseKeyString(b64(testPriv(1).Public().(ed25519.PublicKey))); err == nil {
		t.Fatal("a bare key was accepted")
	}
}

func TestEndorsedKeyIsAdded(t *testing.T) {
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	note := endorse(t, testPriv(1), testPriv(2))
	info, err := s.AddEndorsed(vkey(testPriv(2)), note)
	if err != nil || info.How != HowEndorsed || info.EndorsedBy != fpOf(t, testPriv(1)) {
		t.Fatalf("%+v %v", info, err)
	}
	trusted, _ := s.Trusted()
	if len(trusted) != 2 {
		t.Fatal(len(trusted))
	}
	// the files of the added key are readable and are checked again by the next Load
	all, err := s.Load()
	if err != nil || len(all) != 2 {
		t.Fatal(all, err)
	}
	if _, err := s.AddEndorsed(vkey(testPriv(2)), note); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("err %v", err)
	}
}

func TestKeyWithoutAValidEndorsementIsRefused(t *testing.T) {
	good := endorse(t, testPriv(1), testPriv(2))
	cases := map[string]func() []byte{
		"no endorsement":                                      func() []byte { return []byte("x\n") },
		"an endorsement by an unknown key":                    func() []byte { return endorse(t, testPriv(9), testPriv(2)) },
		"a forged endorsement (signed by the new key itself)": func() []byte { return endorse(t, testPriv(2), testPriv(2)) },
		"the endorsement of another key":                      func() []byte { return endorse(t, testPriv(1), testPriv(4)) },
		"the signature bytes of a good one on other text": func() []byte {
			// the text is changed after signing
			return []byte(strings.Replace(string(good), "key: ", "key:  ", 1))
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			s, ship := newStore(t)
			putShippedKey(t, ship, 1)
			_, err := s.AddEndorsed(vkey(testPriv(2)), mk())
			if !errors.Is(err, ErrNoStatement) && !errors.Is(err, ErrStatementFor) {
				t.Fatalf("err %v", err)
			}
			if trusted, _ := s.Trusted(); len(trusted) != 1 {
				t.Fatal("the key was added")
			}
		})
	}
}

func TestRetiredKeyCannotEndorse(t *testing.T) {
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	putShippedKey(t, ship, 3)
	note := endorse(t, testPriv(1), testPriv(2))
	if err := s.Retire(fpOf(t, testPriv(1)), "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEndorsed(vkey(testPriv(2)), note); !errors.Is(err, ErrNoStatement) {
		t.Fatalf("a retired key endorsed: %v", err)
	}
}

func TestLocalAddNeedsTheFingerprint(t *testing.T) {
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	if _, err := s.AddLocal(vkey(testPriv(2)), fpOf(t, testPriv(3))); !errors.Is(err, ErrFingerprint) {
		t.Fatalf("err %v", err)
	}
	if _, err := s.AddLocal(vkey(testPriv(2)), "abc"); !errors.Is(err, ErrFingerprint) {
		t.Fatalf("err %v", err)
	}
	info, err := s.AddLocal(vkey(testPriv(2)), fpOf(t, testPriv(2)))
	if err != nil || info.How != HowLocal || info.EndorsedBy != "" {
		t.Fatalf("%+v %v", info, err)
	}
}

func TestRetireRules(t *testing.T) {
	s, ship := newStore(t)
	a := putShippedKey(t, ship, 1)
	b := putShippedKey(t, ship, 2)
	if err := s.Retire(strings.Repeat("0", 64), "t"); !errors.Is(err, ErrKeyUnknown) {
		t.Fatal(err)
	}
	if err := s.Retire(a, "t"); err != nil {
		t.Fatal(err)
	}
	if err := s.Retire(a, "t"); err != nil { // again: the same
		t.Fatal(err)
	}
	if err := s.Retire(b, "t"); !errors.Is(err, ErrLastKey) {
		t.Fatalf("the last key was retired: %v", err)
	}
	all, _ := s.Load()
	for _, k := range all {
		if (k.Fingerprint == a) != k.Retired {
			t.Fatalf("%+v", k)
		}
	}
	// a leftover temporary file of a run that died does not break the set
	os.WriteFile(filepath.Join(s.AddedDir, ".tmp-0011"), []byte("junk"), 0o644)
	if _, err := s.Load(); err != nil {
		t.Fatal(err)
	}
}

func TestKeyIDCollisionIsRefused(t *testing.T) {
	// two different keys with one key id would make the note check ambiguous; the id is 32 bits, so a collision is made by hand: the set is
	// loaded from files whose key strings name the same id for different keys, which ParseKeyString refuses (the id must be the one of the key)
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	bad := "kingres-verify-release+" + strings.Split(vkey(testPriv(1)), "+")[1] + "+" + strings.SplitN(vkey(testPriv(2)), "+", 3)[2]
	if _, err := ParseKeyString(bad); !errors.Is(err, ErrKeyInvalid) {
		t.Fatalf("err %v", err)
	}
	_ = s
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// A package can retire a key for every server that installs it (review M3).
func TestShippedRetirementRetiresTheKey(t *testing.T) {
	s, ship := newStore(t)
	a := putShippedKey(t, ship, 1)
	putShippedKey(t, ship, 2)
	if err := os.WriteFile(filepath.Join(ship, a+".retired"), []byte("retired: 2026-12-01\nby: project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	trusted, err := s.Trusted()
	if err != nil || len(trusted) != 1 {
		t.Fatalf("%d %v", len(trusted), err)
	}
	if err := s.Unretire(a); !errors.Is(err, ErrKeyFile) {
		t.Fatalf("a retirement that a package ships was undone: %v", err)
	}
}

// The shipped directory must exist: a set that shrinks silently because a parent was renamed is not accepted (review L7).
func TestMissingShippedDirectoryIsAnError(t *testing.T) {
	s, _ := newStore(t)
	os.RemoveAll(s.ShippedDir)
	if _, err := s.Trusted(); !errors.Is(err, ErrKeyFile) {
		t.Fatalf("err %v", err)
	}
}

func TestParentsOfTheKeyDirectoryAreChecked(t *testing.T) {
	dir := testdir.New(t)
	ship := filepath.Join(dir, "parent", "shipped")
	if err := os.MkdirAll(ship, 0o755); err != nil {
		t.Fatal(err)
	}
	putShippedKey(t, ship, 1)
	s := &KeyStore{ShippedDir: ship, AddedDir: filepath.Join(dir, "keys"), CheckOwner: func(fi fs.FileInfo) error {
		if fi.Name() == "parent" {
			return errors.New("a user other than root can write it")
		}
		return nil
	}}
	if _, err := s.Load(); !errors.Is(err, ErrKeyFile) {
		t.Fatalf("a parent that anybody can write was accepted: %v", err)
	}
}

func TestStraysAreIgnoredAndReported(t *testing.T) {
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	os.WriteFile(filepath.Join(ship, "x.rpmnew"), []byte("x"), 0o644)
	if _, err := s.Trusted(); err != nil {
		t.Fatal(err)
	}
	if st := s.Strays(); len(st) != 1 || !strings.Contains(st[0], "rpmnew") {
		t.Fatalf("%q", st)
	}
	// a name that looks like a key file but is not the fingerprint of its key is still an error
	os.WriteFile(filepath.Join(ship, strings.Repeat("a", 64)+".key"), []byte(vkey(testPriv(1))+"\n"), 0o644)
	if _, err := s.Load(); !errors.Is(err, ErrKeyFile) {
		t.Fatalf("err %v", err)
	}
}

func TestRetirementStatementRules(t *testing.T) {
	s, ship := newStore(t)
	a := putShippedKey(t, ship, 1)
	b := putShippedKey(t, ship, 2)
	// signed by the key itself, for another key, signed by an unknown key
	if err := s.RetireSigned(a, retirement(t, testPriv(1), a)); !errors.Is(err, ErrNoStatement) {
		t.Fatalf("a key retired itself: %v", err)
	}
	if err := s.RetireSigned(a, retirement(t, testPriv(2), b)); !errors.Is(err, ErrStatementFor) {
		t.Fatalf("a statement for another key: %v", err)
	}
	if err := s.RetireSigned(a, retirement(t, testPriv(9), a)); !errors.Is(err, ErrNoStatement) {
		t.Fatalf("an unknown signer: %v", err)
	}
	// an endorsement is not a retirement
	if err := s.RetireSigned(a, endorse(t, testPriv(2), testPriv(1))); !errors.Is(err, ErrStatementFor) {
		t.Fatalf("an endorsement retired a key: %v", err)
	}
	// an old statement
	old, _ := SignRetirement(testPriv(2), a, testNow.AddDate(-2, 0, 0), testNow.AddDate(-1, 0, 0))
	if err := s.RetireSigned(a, old); !errors.Is(err, ErrStatementExpired) {
		t.Fatalf("an expired statement: %v", err)
	}
	if err := s.RetireSigned(a, retirement(t, testPriv(2), a)); err != nil {
		t.Fatal(err)
	}
	// retired for good: not added again, and root can undo it
	if _, err := s.AddEndorsed(vkey(testPriv(1)), endorse(t, testPriv(2), testPriv(1))); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("err %v", err)
	}
	if err := s.Unretire(a); err != nil {
		t.Fatal(err)
	}
	if trusted, _ := s.Trusted(); len(trusted) != 2 {
		t.Fatal("not unretired")
	}
}
