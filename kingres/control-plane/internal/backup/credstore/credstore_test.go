// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// throwaway values made for the test: no real secret is in the repository
func sample() Credentials {
	return Credentials{AccessKeyID: "AKIATESTONLY000001", SecretAccessKey: "test-secret-" + strings.Repeat("s", 24), SessionToken: "test-token-" + strings.Repeat("t", 16),
		SharedKey: bytes.Repeat([]byte{7}, 32)}
}

func TestCredentialsAreSealedAndComeBack(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	c := sample()
	if err := s.Put(3, 1, c); err != nil {
		t.Fatal(err)
	}
	got, gen, err := s.Get(3)
	if err != nil || gen != 1 || got.AccessKeyID != c.AccessKeyID || got.SecretAccessKey != c.SecretAccessKey || got.SessionToken != c.SessionToken || !bytes.Equal(got.SharedKey, c.SharedKey) {
		t.Fatalf("%v %d", err, gen)
	}
	raw, err := os.ReadFile(filepath.Join(s.Dir, "backup", "repositories", "3.cred"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{c.SecretAccessKey, c.SessionToken, c.AccessKeyID} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("%q is in the file in the clear", secret)
		}
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{filepath.Join(s.Dir, "backup", "repositories", "3.cred"), filepath.Join(s.Dir, "backup", "backup.key")} {
			if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
				t.Fatalf("%s: %v %v", p, fi, err)
			}
		}
	}
	if g, err := s.Generation(3); err != nil || g != 1 {
		t.Fatalf("%d %v", g, err)
	}
	if _, _, err := s.Get(4); !errors.Is(err, ErrMissing) {
		t.Fatalf("a repository that has no file: %v", err)
	}
	if err := s.Remove(3); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(3); err != nil {
		t.Fatalf("removing what is not there: %v", err)
	}
	if _, _, err := s.Get(3); !errors.Is(err, ErrMissing) {
		t.Fatalf("after the removal: %v", err)
	}
}

func TestAGenerationNeverGoesBackAndTheFileIsBoundToItsRepository(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	if err := s.Put(1, 5, sample()); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(1, 4, sample()); !errors.Is(err, ErrOlderGeneration) {
		t.Fatalf("an older generation over a newer: %v", err)
	}
	if err := s.Put(1, 5, sample()); err != nil {
		t.Fatalf("the same generation is written again: %v", err)
	}
	if err := s.Put(1, 6, Credentials{AccessKeyID: "AKIANEWONE", SecretAccessKey: "x"}); err != nil {
		t.Fatal(err)
	}
	if c, g, _ := s.Get(1); g != 6 || c.AccessKeyID != "AKIANEWONE" {
		t.Fatalf("%v %d", c.AccessKeyID, g)
	}
	// the file of one repository put under the name of another does not open
	src := filepath.Join(s.Dir, "backup", "repositories", "1.cred")
	b, _ := os.ReadFile(src)
	if err := os.WriteFile(filepath.Join(s.Dir, "backup", "repositories", "2.cred"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(2); !errors.Is(err, ErrOpen) {
		t.Fatalf("another repository's file: %v", err)
	}
	// an old file put back over a new one (its generation is in the clear in the header, and in what authenticates it)
	old := bytes.Clone(b)
	binaryPutGeneration(old, 5)
	if err := os.WriteFile(src, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(1); !errors.Is(err, ErrOpen) {
		t.Fatalf("a header that was changed: %v", err)
	}
	// a changed byte, and the key of another server
	bad := bytes.Clone(b)
	bad[len(bad)-1] ^= 1
	if err := os.WriteFile(src, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(1); !errors.Is(err, ErrOpen) {
		t.Fatalf("a changed byte: %v", err)
	}
	if err := os.WriteFile(src, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "backup", "backup.key"), bytes.Repeat([]byte{1}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(1); !errors.Is(err, ErrOpen) {
		t.Fatalf("the key of another server: %v", err)
	}
}

func binaryPutGeneration(b []byte, g uint64) {
	for i := 0; i < 8; i++ {
		b[4+i] = byte(g >> (56 - 8*i))
	}
}

func TestNoFormatOfTheValueShowsASecret(t *testing.T) {
	c := sample()
	j, _ := json.Marshal(c)
	texts := []string{fmt.Sprint(c), fmt.Sprintf("%v %+v %#v %s %q", c, c, c, c, c), string(j), fmt.Sprint(&c), fmt.Sprint([]Credentials{c}), fmt.Sprint(map[string]Credentials{"k": c}),
		fmt.Sprintf("%v", struct{ C Credentials }{c})}
	for _, txt := range texts {
		for _, secret := range []string{c.SecretAccessKey, c.SessionToken, c.AccessKeyID} {
			if strings.Contains(txt, secret) {
				t.Fatalf("%q shows a secret", txt)
			}
		}
	}
}

func TestTheFingerprintShowsThatTwoServersHoldTheSameSecretAndNothingMore(t *testing.T) {
	a, b := sample(), sample()
	salt := []byte("a salt of this repository")
	if Fingerprint(a, salt) != Fingerprint(b, salt) {
		t.Fatal("the same secret has two fingerprints")
	}
	b.SecretAccessKey += "x"
	if Fingerprint(a, salt) == Fingerprint(b, salt) {
		t.Fatal("two secrets have one fingerprint")
	}
	if Fingerprint(a, salt) == Fingerprint(a, []byte("another salt")) {
		t.Fatal("the salt does not matter")
	}
	if len(Fingerprint(a, salt)) != 16 || strings.Contains(Fingerprint(a, salt), a.SecretAccessKey) {
		t.Fatal("the fingerprint is not short")
	}
}

// M11 of the review: a key of this server that was cut off before it was written (an empty file) is no key, so that the first credentials that are sealed afterwards are not
// lost with it; the key is made whole or not at all and leaves no scratch file.
func TestAnEmptyKeyFileIsMadeAnewAndNoScratchFileIsLeft(t *testing.T) {
	dir := t.TempDir()
	s := Store{Dir: dir}
	if err := os.MkdirAll(filepath.Join(dir, "backup"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "backup", keyName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(1, 1, Credentials{AccessKeyID: "a", SecretAccessKey: "b"}); err != nil {
		t.Fatal(err)
	}
	c, _, err := s.Get(1)
	if err != nil || c.SecretAccessKey != "b" {
		t.Fatalf("%v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "backup", keyName))
	if err != nil || len(b) != 32 {
		t.Fatalf("the key: %d bytes, %v", len(b), err)
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "backup"))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".key-") {
			t.Fatalf("a scratch file is left: %s", e.Name())
		}
	}
	// a read never makes a key
	if _, err := (Store{Dir: t.TempDir()}).key(false); err == nil {
		t.Fatal("a read made a key")
	}
}
