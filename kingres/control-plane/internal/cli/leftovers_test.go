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
	if err := writeNewFile(p, []byte("one\n")); err != nil {
		t.Fatal(err)
	}
	if err := writeNewFile(p, []byte("two\n")); err == nil {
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
	// /etc/hosts is owned by root and not writable by us; a 0600 mode cannot be faked there, so the
	// mode check (0644) refuses it first. The ownership branch is reached through checkConfigAccess
	// with a file of our own: it must pass.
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
