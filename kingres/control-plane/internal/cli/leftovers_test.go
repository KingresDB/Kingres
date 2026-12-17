// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWriteNewFileRefusesAnExistingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "proof.json")
	if err := writeNewFile(p, []byte("one\n"), false); err != nil {
		t.Fatal(err)
	}
	if err := writeNewFile(p, []byte("two\n"), false); err == nil {
		t.Fatal("an existing file was overwritten")
	}
	if b, _ := os.ReadFile(p); string(b) != "one\n" {
		t.Fatalf("content %q", b)
	}
}

func TestReadProblemCutsAtARuneBoundary(t *testing.T) {
	body := strings.Repeat("a", 299) + strings.Repeat("é", 20) // the 300th byte is inside a rune
	resp := &http.Response{StatusCode: 500, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
	ae := readProblem(resp)
	if !utf8.ValidString(ae.Detail) {
		t.Fatalf("invalid UTF-8: %q", ae.Detail)
	}
	if !strings.HasSuffix(ae.Detail, "...") {
		t.Fatalf("not cut: %q", ae.Detail)
	}
}

func TestConfigSymlinkToOwnFileStillLoads(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix ownership")
	}
	if os.Getuid() == 0 {
		t.Skip("root owns everything it makes")
	}
	// a symlink to a file of our own loads (the refusals are in config_unix_test.go, where the user is injected)
	dir := t.TempDir()
	real := filepath.Join(dir, "real.json")
	if err := os.WriteFile(real, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	if _, err := LoadConfig(link); err != nil {
		t.Fatalf("a symlink to our own file: %v", err)
	}
}

func TestWriteNewFileForceReplacesAFileAndASymlinkNotItsTarget(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "proof.json")
	if err := writeNewFile(p, []byte("one\n"), false); err != nil {
		t.Fatal(err)
	}
	if err := writeNewFile(p, []byte("two\n"), true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "two\n" {
		t.Fatalf("content %q", b)
	}
	err := writeNewFile(p, []byte("three\n"), false)
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("the refusal does not name --force: %v", err)
	}
	// a symlink in its place is replaced, the file it points to keeps its content
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
	if err := writeNewFile(link, []byte("new\n"), true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep\n" {
		t.Fatalf("the target was written: %q", b)
	}
	if b, _ := os.ReadFile(link); string(b) != "new\n" {
		t.Fatalf("link content %q", b)
	}
	// no temporary file is left behind
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".kingres-proof-") {
			t.Errorf("left behind: %s", e.Name())
		}
	}
}
