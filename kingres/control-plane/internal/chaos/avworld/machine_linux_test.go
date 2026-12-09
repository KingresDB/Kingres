// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package avworld

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckBenchOwner(t *testing.T) {
	bench := filepath.Join(t.TempDir(), "bench")
	rig := filepath.Join(bench, "rig")
	if err := os.MkdirAll(rig, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"budget-fs.sh", "common.sh"} {
		if err := os.WriteFile(filepath.Join(rig, f), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{bench, rig} { // the umask may have removed bits; set what the test needs
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkBenchOwner(bench); err != nil {
		t.Fatalf("a directory of the user: %v", err)
	}
	if err := os.Chmod(filepath.Join(rig, "common.sh"), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := checkBenchOwner(bench); err == nil {
		t.Error("common.sh writable by the group was accepted")
	}
	_ = os.Chmod(filepath.Join(rig, "common.sh"), 0o755)
	if err := os.Chmod(rig, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := checkBenchOwner(bench); err == nil {
		t.Error("rig/ writable by others was accepted")
	}
	_ = os.Chmod(rig, 0o755)
	parent := filepath.Dir(bench)
	if err := os.Chmod(parent, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := checkBenchOwner(bench); err == nil {
		t.Error("a world-writable parent without the sticky bit was accepted")
	}
	if err := os.Chmod(parent, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if err := checkBenchOwner(bench); err != nil {
		t.Errorf("a sticky parent is allowed: %v", err)
	}
}
