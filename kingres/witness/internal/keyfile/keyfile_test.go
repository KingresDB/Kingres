// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package keyfile

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGenerateAndLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "w.key")
	pub, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !priv.Public().(ed25519.PublicKey).Equal(pub) {
		t.Fatal("the loaded key is not the generated one")
	}
	if _, err := Generate(p); err == nil {
		t.Fatal("an existing key was overwritten")
	}
}

func TestLoadRefusals(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(filepath.Join(dir, "none")); err == nil {
		t.Fatal("missing file")
	}
	p := filepath.Join(dir, "bad")
	os.WriteFile(p, []byte("not a seed\n"), 0o600)
	if _, err := Load(p); err == nil || strings.Contains(err.Error(), "not a seed") {
		t.Fatalf("a key file that is not a seed: %v (and the content must not be in the message)", err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("file modes")
	}
	q := filepath.Join(dir, "w.key")
	if _, err := Generate(q); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o644, 0o660} {
		os.Chmod(q, mode)
		if _, err := Load(q); err == nil || !strings.Contains(err.Error(), "0600") {
			t.Errorf("mode %v accepted: %v", mode, err)
		}
	}
	os.Chmod(q, 0o400)
	if _, err := Load(q); err != nil {
		t.Errorf("mode 0400 refused: %v", err)
	}
	l := filepath.Join(dir, "link")
	os.Symlink(q, l)
	if _, err := Load(l); err == nil {
		t.Error("a link was followed")
	}
}
