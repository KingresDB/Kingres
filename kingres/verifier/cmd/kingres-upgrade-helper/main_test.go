// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/upgrade"
)

func keyOf(seed byte) (string, string) {
	s := bytes.Repeat([]byte{seed}, ed25519.SeedSize)
	pub := ed25519.NewKeyFromSeed(s).Public().(ed25519.PublicKey)
	k, _ := upgrade.ParseKeyString(release.VKey(pub))
	return release.VKey(pub), upgrade.Fingerprint(k)
}

func store(t *testing.T) *upgrade.KeyStore {
	dir := t.TempDir()
	ship := filepath.Join(dir, "shipped")
	if err := os.MkdirAll(ship, 0o755); err != nil {
		t.Fatal(err)
	}
	ks, fp := keyOf(1)
	if err := os.WriteFile(filepath.Join(ship, fp+".key"), []byte(ks+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &upgrade.KeyStore{ShippedDir: ship, AddedDir: filepath.Join(dir, "keys"), CheckOwner: func(fs.FileInfo) error { return nil }}
}

func TestKeysAddLocalNeedsTheRightFingerprint(t *testing.T) {
	s := store(t)
	ks, fp := keyOf(2)
	var out, errw, aud bytes.Buffer
	// the wrong fingerprint, typed at the prompt: nothing is added
	_, wrong := keyOf(3)
	if code := runKeys(s, []string{"add-local", "--key-string", ks}, strings.NewReader(wrong+"\n"), &out, &errw, &aud, nil); code != 1 {
		t.Fatalf("code %d, %s", code, errw.String())
	}
	if trusted, _ := s.Trusted(); len(trusted) != 1 {
		t.Fatal("the key was added")
	}
	if !strings.Contains(out.String(), fp) || !strings.Contains(out.String(), "not endorsed") {
		t.Fatalf("the screen does not show the fingerprint and the warning: %s", out.String())
	}
	// the right one by the flag
	out.Reset()
	errw.Reset()
	if code := runKeys(s, []string{"add-local", "--key-string", ks, "--fingerprint", fp}, strings.NewReader(""), &out, &errw, &aud, nil); code != 0 {
		t.Fatalf("code %d, %s", code, errw.String())
	}
	if trusted, _ := s.Trusted(); len(trusted) != 2 {
		t.Fatal("the key was not added")
	}
	// the right one at the prompt, for a third key, from a file
	ks3, fp3 := keyOf(4)
	f := filepath.Join(t.TempDir(), "k")
	os.WriteFile(f, []byte(ks3+"\n"), 0o600)
	if code := runKeys(s, []string{"add-local", "--key-file", f}, strings.NewReader(fp3+"\n"), &out, &errw, &aud, nil); code != 0 {
		t.Fatalf("code %d, %s", code, errw.String())
	}
	if n := strings.Count(aud.String(), "\n"); n != 3 || !strings.Contains(aud.String(), `"local":true`) {
		t.Fatalf("audit: %q", aud.String())
	}
}

func TestKeysRefusals(t *testing.T) {
	s := store(t)
	var out, errw, aud bytes.Buffer
	for _, args := range [][]string{
		{}, {"nothing"}, {"add-local"}, {"add-local", "--key-string", "x", "--key-file", "y"}, {"add-local", "--key-string", "kingres-verify-release+00000000+AAAA", "--fingerprint", strings.Repeat("0", 64)},
		{"retire"}, {"retire", strings.Repeat("0", 64)},
	} {
		if code := runKeys(s, args, strings.NewReader(""), &out, &errw, &aud, nil); code == 0 {
			t.Errorf("%v succeeded", args)
		}
	}
	// the last key is not retired
	_, fp := keyOf(1)
	if code := runKeys(s, []string{"retire", fp}, strings.NewReader(""), &out, &errw, &aud, nil); code != 1 {
		t.Fatalf("code %d", code)
	}
}

func TestKeysList(t *testing.T) {
	s := store(t)
	var out, errw bytes.Buffer
	if code := runKeys(s, []string{"list"}, nil, &out, &errw, &errw, nil); code != 0 || !strings.Contains(out.String(), "trusted") || !strings.Contains(out.String(), "shipped") {
		t.Fatalf("%d %q %q", code, out.String(), errw.String())
	}
}

func TestRunRefusesWithoutRootOrManager(t *testing.T) {
	var out, errw bytes.Buffer
	if run(nil, nil, &out, &errw) != 2 || run([]string{"frobnicate"}, nil, &out, &errw) != 2 {
		t.Fatal("unknown command accepted")
	}
	if os.Geteuid() != 0 {
		if run([]string{"keys", "list"}, nil, &out, &errw) != 2 {
			t.Fatal("keys ran without root")
		}
		if run([]string{"serve"}, nil, &out, &errw) != 1 {
			t.Fatal("serve ran without root")
		}
	}
	if _, err := manager(); err == nil {
		t.Fatal("a build without a package manager has one")
	}
	packageManager = "dpkg"
	defer func() { packageManager = "" }()
	if m, err := manager(); err != nil || m.Kind() != "dpkg" {
		t.Fatal(err)
	}
}

// A local change takes the same lock as the socket path, and refuses when another request holds it (review M2).
func TestKeysChangesTakeTheLock(t *testing.T) {
	s := store(t)
	ks, fp := keyOf(2)
	var out, errw, aud bytes.Buffer
	busy := func() (func(), error) { return nil, errors.New("busy") }
	if code := runKeys(s, []string{"add-local", "--key-string", ks, "--fingerprint", fp}, strings.NewReader(""), &out, &errw, &aud, busy); code != 1 {
		t.Fatalf("code %d", code)
	}
	if trusted, _ := s.Trusted(); len(trusted) != 1 {
		t.Fatal("a key was added without the lock")
	}
	taken := 0
	free := func() (func(), error) { taken++; return func() { taken-- }, nil }
	if code := runKeys(s, []string{"add-local", "--key-string", ks, "--fingerprint", fp}, strings.NewReader(""), &out, &errw, &aud, free); code != 0 || taken != 0 {
		t.Fatalf("code %d, lock count %d", code, taken)
	}
	// list needs no lock
	if code := runKeys(s, []string{"list"}, nil, &out, &errw, &aud, busy); code != 0 {
		t.Fatal(code)
	}
}

// retire and unretire: root can undo a retirement that the socket or root made (review M2).
func TestKeysUnretire(t *testing.T) {
	s := store(t)
	ks, fp := keyOf(2)
	var out, errw, aud bytes.Buffer
	if code := runKeys(s, []string{"add-local", "--key-string", ks, "--fingerprint", fp}, nil, &out, &errw, &aud, nil); code != 0 {
		t.Fatal(errw.String())
	}
	if code := runKeys(s, []string{"retire", fp}, nil, &out, &errw, &aud, nil); code != 0 {
		t.Fatal(errw.String())
	}
	if trusted, _ := s.Trusted(); len(trusted) != 1 {
		t.Fatal("not retired")
	}
	if code := runKeys(s, []string{"unretire", fp}, nil, &out, &errw, &aud, nil); code != 0 {
		t.Fatal(errw.String())
	}
	if trusted, _ := s.Trusted(); len(trusted) != 2 {
		t.Fatal("not unretired")
	}
	if code := runKeys(s, []string{"unretire", fp}, nil, &out, &errw, &aud, nil); code == 0 {
		t.Fatal("unretired twice")
	}
	if code := runKeys(s, []string{"unretire"}, nil, &out, &errw, &aud, nil); code != 2 {
		t.Fatal(code)
	}
}

// Q1: "keys record-shipped" is called by the maintainer script of a package that the helper installs, while the helper holds the lock: it takes none.
func TestRecordShippedNeedsNoLock(t *testing.T) {
	s := store(t)
	s.SeenDir = filepath.Join(filepath.Dir(s.AddedDir), "seen")
	var out, errw, aud bytes.Buffer
	busy := func() (func(), error) { return nil, errors.New("another request is running") }
	if code := runKeys(s, []string{"record-shipped"}, nil, &out, &errw, &aud, busy); code != 0 {
		t.Fatalf("code %d: %s", code, errw.String())
	}
	_, fp := keyOf(1)
	if _, err := os.Stat(filepath.Join(s.SeenDir, fp)); err != nil {
		t.Fatal("the shipped key was not recorded")
	}
	// a command that changes the set still needs the lock
	ks, fp2 := keyOf(2)
	if code := runKeys(s, []string{"add-local", "--key-string", ks, "--fingerprint", fp2}, nil, &out, &errw, &aud, busy); code != 1 {
		t.Fatalf("code %d", code)
	}
}
