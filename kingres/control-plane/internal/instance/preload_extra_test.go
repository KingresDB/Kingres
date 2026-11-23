// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package instance

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A step that is repeated (its answer was lost, the leader changed) writes the same list again: the kept copy of the previous list must stay the previous
// list, so that a rollback that reads it does not put the bad list back.
func TestSetExtraPreloadIsIdempotent(t *testing.T) {
	m := fakeManager(t)
	prev := func() string {
		b, err := os.ReadFile(m.extraPath() + ".prev")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if err := m.SetExtraPreload([]string{"pgaudit"}); err != nil {
		t.Fatal(err)
	}
	if prev() != "" {
		t.Fatalf("the previous list of a first write is empty, not %q", prev())
	}
	if err := m.SetExtraPreload([]string{"pgaudit", "pg_cron"}); err != nil {
		t.Fatal(err)
	}
	if prev() != "pgaudit\n" {
		t.Fatalf("previous %q", prev())
	}
	for i := 0; i < 3; i++ {
		if err := m.SetExtraPreload([]string{"pgaudit", "pg_cron"}); err != nil {
			t.Fatal(err)
		}
	}
	if prev() != "pgaudit\n" {
		t.Fatalf("a repeated write replaced the previous list with %q", prev())
	}
	if got, _ := m.ExtraPreload(); !reflect.DeepEqual(got, []string{"pgaudit", "pg_cron"}) {
		t.Fatalf("%v", got)
	}
	// Another order is a change.
	if err := m.SetExtraPreload([]string{"pg_cron", "pgaudit"}); err != nil {
		t.Fatal(err)
	}
	if prev() != "pgaudit\npg_cron\n" {
		t.Fatalf("previous after a reorder %q", prev())
	}
	// The empty list is a file with nothing in it; written where there is no file it creates none.
	if err := m.SetExtraPreload(nil); err != nil {
		t.Fatal(err)
	}
	if got, err := m.ExtraPreload(); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	m2 := fakeManager(t)
	if err := m2.SetExtraPreload(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m2.extraPath()); !os.IsNotExist(err) {
		t.Fatalf("an empty list made a file: %v", err)
	}
}

// The lines of a log that may hold a secret are never passed on.
func TestFirstLinesDropsSecretLines(t *testing.T) {
	in := "FATAL: could not access file x\nDETAIL: password authentication failed for user kingresd\nthe pwfile is /x/pwfile\nSCRAM-SHA-256\nHINT: a token abc\nLOG: ok\n\n"
	if got := firstLines(in, 10); got != "FATAL: could not access file x | LOG: ok" {
		t.Fatalf("%q", got)
	}
	if firstLines("a\nb\nc", 2) != "a | b" {
		t.Fatal("the first n lines")
	}
	if got := firstLines(strings.Repeat("x", 2000), 1); len(got) > 700 {
		t.Fatalf("%d", len(got))
	}
}

func TestExtensionFileDigest(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil { //nolint:gosec // a test directory
		t.Fatal(err)
	}
	for _, p := range []string{"initdb", "pg_ctl"} {
		if err := os.WriteFile(filepath.Join(bin, p), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // a test script
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "extensions", "x"), 0o755); err != nil { //nolint:gosec // a test directory
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "extensions", "x", "x.so"), []byte("hello\n"), 0o644); err != nil { //nolint:gosec // a test file
		t.Fatal(err)
	}
	m, err := New(Options{Root: t.TempDir(), BinDir: bin})
	if err != nil {
		t.Fatal(err)
	}
	sha, ok, err := m.ExtensionFile("x/x.so")
	if err != nil || !ok || sha != "5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03" {
		t.Fatalf("%s %v %v", sha, ok, err)
	}
	if _, ok, err := m.ExtensionFile("x/none.so"); ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	for _, bad := range []string{"", "../x", "/etc/passwd", "x/../../y", "a b", "a'b"} {
		if _, _, err := m.ExtensionFile(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
