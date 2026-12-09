// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

func TestShippedKeysOfReadsOnlyOnTheImageAndLogsEachSetOfWarningsOnce(t *testing.T) {
	dir := t.TempDir()
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	ks, fp := upgradetest.KeyOf(pub)
	if err := os.WriteFile(filepath.Join(dir, fp+".key"), []byte(ks+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	image := false
	read := shippedKeysWith("s1", log, func() bool { return image }, upgradepeer.ShippedKeys{Dir: dir, Check: func(fs.FileInfo) error { return nil }})
	// a package server in a container: no keys from the files and no warning, even with a stray file
	if err := os.WriteFile(filepath.Join(dir, "stray.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != nil || out.Len() != 0 {
		t.Fatalf("not an image: %+v %q", got, out.String())
	}
	image = true
	if got := read(); len(got) != 1 || got[0].Fingerprint != fp {
		t.Fatalf("image: %+v", got)
	}
	read()
	read()
	if n := strings.Count(out.String(), "stray.txt"); n != 1 {
		t.Errorf("the warning was logged %d times: %q", n, out.String())
	}
	// a different set of warnings is logged again
	if err := os.WriteFile(filepath.Join(dir, "stray2.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	read()
	if n := strings.Count(out.String(), "stray2.txt"); n != 1 {
		t.Errorf("the second set was logged %d times: %q", n, out.String())
	}
}
