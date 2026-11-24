// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

//go:build linux

package instance

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A scratch directory that an earlier run left (older than the limit) is removed after its postmaster was stopped through its pid file; a recent one is not
// touched (another check may be running).
func TestSweepScratchRemovesOrphans(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "stops")
	script := "#!/bin/sh\necho \"$@\" >> " + marker + "\nexit 0\n"
	for _, p := range []string{"initdb", "pg_ctl"} {
		if err := os.WriteFile(filepath.Join(bin, p), []byte(script), 0o755); err != nil { //nolint:gosec // a test script
			t.Fatal(err)
		}
	}
	m, err := New(Options{Root: t.TempDir(), BinDir: bin})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string, age time.Duration, running bool) string {
		d := filepath.Join(m.root, name)
		if err := os.MkdirAll(filepath.Join(d, "data"), 0o700); err != nil {
			t.Fatal(err)
		}
		if running {
			if err := os.WriteFile(filepath.Join(d, "data", "postmaster.pid"), []byte("1"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(d, at, at); err != nil {
			t.Fatal(err)
		}
		return d
	}
	old := mk("scratch-preload-old", time.Hour, true)
	oldQuiet := mk("scratch-preload-oldquiet", time.Hour, false)
	recent := mk("scratch-preload-recent", time.Minute, true)
	other := mk("instance-dir", time.Hour, false)
	m.sweepScratch(context.Background())
	for _, d := range []string{old, oldQuiet} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Errorf("%s was not removed", d)
		}
	}
	for _, d := range []string{recent, other} {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("%s must stay: %v", d, err)
		}
	}
	stops, _ := os.ReadFile(marker)
	if got := string(stops); strings.Count(got, "stop") != 1 || !strings.Contains(got, filepath.Join("scratch-preload-old", "data")) || !strings.Contains(got, "immediate") {
		t.Errorf("pg_ctl calls: %q", got)
	}
}

// The scratch instance accepts no connection at all: initdb is told to reject every one (the instance is on a loopback port that any local user could reach).
func TestScratchInitdbRejectsEveryConnection(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\necho \"$@\" >> " + marker + "\nexit 1\n"
	for _, p := range []string{"initdb", "pg_ctl"} {
		if err := os.WriteFile(filepath.Join(bin, p), []byte(script), 0o755); err != nil { //nolint:gosec // a test script
			t.Fatal(err)
		}
	}
	m, err := New(Options{Root: t.TempDir(), BinDir: bin})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.ScratchStart(context.Background(), []string{"pg_stat_statements"}, 0); err == nil {
		t.Fatal("a failed initdb was not reported")
	}
	args, _ := os.ReadFile(marker)
	if !strings.Contains(string(args), "--auth=reject") {
		t.Fatalf("initdb was called with %q", args)
	}
}
