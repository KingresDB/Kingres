// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// In the build of the cluster tests a file makes the volume look as full as the test wants: the source, the status of the server and the answer of the store follow it, and
// without the file the answer is the volume's own.
func TestTheTestBuildCanMakeAVolumeLookFull(t *testing.T) {
	dir := t.TempDir()
	src := upgradeFreeSource(dir)
	if runtime.GOOS == "linux" {
		if v, ok := src(dir); !ok || v <= 0 {
			t.Fatalf("the volume's own answer: %d %v", v, ok)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "upgrade"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "upgrade", "free-bytes"), []byte("12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, ok := src(dir); !ok || v != 12345 {
		t.Errorf("with the file: %d %v", v, ok)
	}
	sp := upgradeSpace(filepath.Join(dir, "upgrade", "releases"), dir, src)()
	if sp.FreeStore != 12345 || sp.FreeData != 12345 {
		t.Errorf("the status of the server: %+v", sp)
	}
	_ = os.WriteFile(filepath.Join(dir, "upgrade", "free-bytes"), []byte("not a number"), 0o600)
	if v, ok := src(dir); ok && v == 12345 {
		t.Error("a file that is not a number was read")
	}
}
