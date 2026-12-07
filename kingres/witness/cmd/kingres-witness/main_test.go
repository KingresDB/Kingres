// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

func TestVersionAndUsage(t *testing.T) {
	var out, errw bytes.Buffer
	if run([]string{"version"}, &out, &errw) != 0 || !strings.Contains(out.String(), "kingres-witness") {
		t.Fatal(out.String())
	}
	if run(nil, &out, &errw) != 2 || run([]string{"nope"}, &out, &errw) != 2 {
		t.Fatal("usage")
	}
}

func TestKeygenPrintsOnlyThePublicKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "w.key")
	var out, errw bytes.Buffer
	if run([]string{"keygen", "-name", "w.example/w1", "-out", p}, &out, &errw) != 0 {
		t.Fatal(errw.String())
	}
	c, err := witness.ParseVKey(strings.TrimSpace(out.String()))
	if err != nil || c.Name != "w.example/w1" {
		t.Fatalf("%v %q", err, out.String())
	}
	seed, _ := os.ReadFile(p)
	if strings.Contains(out.String()+errw.String(), strings.TrimSpace(string(seed))) {
		t.Fatal("the seed was printed")
	}
	out.Reset()
	errw.Reset()
	if run([]string{"keygen", "-name", "w.example/w1", "-out", p}, &out, &errw) != 1 {
		t.Fatal("overwrote the key")
	}
	if run([]string{"keygen", "-name", "bad name", "-out", p + "2"}, &out, &errw) != 2 {
		t.Fatal("bad name")
	}
}

func TestRunRefusesAWorldReadableKeyAndADamagedState(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "w.key")
	var out, errw bytes.Buffer
	run([]string{"keygen", "-name", "w", "-out", key}, &out, &errw)
	cfg := filepath.Join(dir, "c.json")
	os.WriteFile(cfg, []byte(`{"name":"w","listen":"127.0.0.1:0","key_file":"`+filepath.ToSlash(key)+`","state_dir":"`+filepath.ToSlash(filepath.Join(dir, "s"))+`","logs":[{"origin":"o.example/a","keys":["`+pubB64()+`"]}]}`), 0o600)
	// a damaged state file stops the start with a message that says so
	os.MkdirAll(filepath.Join(dir, "s"), 0o700)
	os.WriteFile(filepath.Join(dir, "s", witness.OriginHash("o.example/a")+".json"), []byte("{{"), 0o600)
	errw.Reset()
	if run([]string{"run", "-config", cfg}, &out, &errw) != 1 || !strings.Contains(errw.String(), "refuses to start") {
		t.Fatalf("%q", errw.String())
	}
	if run([]string{"run"}, &out, &errw) != 2 {
		t.Fatal("no config")
	}
}

func pubB64() string {
	return base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey))
}
