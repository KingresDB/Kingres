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

// fakeManager is a Manager whose programs are never run by these tests (the preload list is a file and a string).
func fakeManager(t *testing.T) *Manager {
	t.Helper()
	bin := t.TempDir()
	for _, p := range []string{"initdb", "pg_ctl"} {
		if err := os.WriteFile(filepath.Join(bin, p), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil { //nolint:gosec // a test script
			t.Fatal(err)
		}
	}
	m, err := New(Options{Root: t.TempDir(), BinDir: bin})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestExtraPreloadRoundTripAndRestore(t *testing.T) {
	m := fakeManager(t)
	if got, err := m.ExtraPreload(); err != nil || got != nil {
		t.Fatalf("no file: %v %v", got, err)
	}
	if err := m.SetExtraPreload([]string{"pg_stat_statements", "pgaudit"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.ExtraPreload(); !reflect.DeepEqual(got, []string{"pg_stat_statements", "pgaudit"}) {
		t.Fatalf("read back %v", got)
	}
	if err := m.SetExtraPreload([]string{"pgaudit"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.ExtraPreload(); !reflect.DeepEqual(got, []string{"pgaudit"}) {
		t.Fatalf("second write %v", got)
	}
	if err := m.RestoreExtraPreload(); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.ExtraPreload(); !reflect.DeepEqual(got, []string{"pg_stat_statements", "pgaudit"}) {
		t.Fatalf("after the restore %v", got)
	}
	// The first write replaces nothing: its restore gives the empty list.
	m2 := fakeManager(t)
	_ = m2.SetExtraPreload([]string{"pgaudit"})
	if err := m2.RestoreExtraPreload(); err != nil {
		t.Fatal(err)
	}
	if got, _ := m2.ExtraPreload(); len(got) != 0 {
		t.Fatalf("restore of the first write: %v", got)
	}
	// A restore with nothing to restore does nothing.
	if err := fakeManager(t).RestoreExtraPreload(); err != nil {
		t.Fatal(err)
	}
}

func TestSetExtraPreloadRefusesBadLists(t *testing.T) {
	m := fakeManager(t)
	for name, l := range map[string][]string{
		"upper case": {"Pgaudit"}, "path": {"../evil"}, "quote": {"a'b"}, "comma": {"a,b"}, "empty": {""}, "twice": {"a", "a"},
		"too many": func() []string {
			var x []string
			for i := 0; i < 33; i++ {
				x = append(x, "lib"+strings.Repeat("a", i%5)+string(rune('a'+i%26))+string(rune('a'+i/26)))
			}
			return x
		}(),
	} {
		if err := m.SetExtraPreload(l); err == nil {
			t.Errorf("%s: the list was accepted", name)
		}
	}
	if got, _ := m.ExtraPreload(); len(got) != 0 {
		t.Fatalf("a refused list was written: %v", got)
	}
}

func TestExtraPreloadFileIsChecked(t *testing.T) {
	m := fakeManager(t)
	if err := os.WriteFile(m.extraPath(), []byte("pgaudit\nbad name\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ExtraPreload(); err == nil {
		t.Fatal("a file with an invalid name was read")
	}
	// An instance never gets an unchecked list: the head alone.
	if got := m.PreloadList(1); got != PreloadLibraries {
		t.Fatalf("PreloadList = %q", got)
	}
}

func TestPreloadListAppendsExtrasAfterTheFixedHead(t *testing.T) {
	m := fakeManager(t)
	if got := m.PreloadList(1); got != PreloadLibraries {
		t.Fatalf("no extras: %q", got)
	}
	if err := m.SetExtraPreload([]string{"pg_stat_statements", "pgaudit"}); err != nil {
		t.Fatal(err)
	}
	if got := m.PreloadList(1); got != PreloadLibraries+",pg_stat_statements,pgaudit" {
		t.Fatalf("with extras: %q", got)
	}
	if got := m.FixedPreload(); len(got) != 3 || got[0] != "kingres_shard" {
		t.Fatalf("FixedPreload = %v", got)
	}
}

func TestWithExtras(t *testing.T) {
	if got := withExtras("a,b", nil); got != "a,b" {
		t.Error(got)
	}
	if got := withExtras("a,b", []string{"c", "b", "d"}); got != "a,b,c,d" {
		t.Errorf("a library of the head is not added twice: %q", got)
	}
}

func TestPreloadChangeIsWrittenIntoTheManagedFile(t *testing.T) {
	s := ManagedSettings{Port: 5432, SocketDir: "/x", Preload: withExtras(PreloadLibraries, []string{"pgaudit"})}
	txt, err := RenderManaged(s)
	if err != nil {
		t.Fatal(err)
	}
	if got := preloadOf(txt); got != PreloadLibraries+",pgaudit" {
		t.Fatalf("the managed file has %q", got)
	}
	if !preloadDiffers(txt, PreloadLibraries) || preloadDiffers(txt, PreloadLibraries+",pgaudit") {
		t.Fatal("preloadDiffers must see the extra library")
	}
}
