// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !kingres_testhooks

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A product build never reads the file that makes a volume look full.
func TestAProductBuildIgnoresTheFreeBytesFile(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "upgrade"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "upgrade", "free-bytes"), []byte("7"), 0o600)
	v, ok := upgradeFreeSource(dir)(dir)
	if runtime.GOOS == "linux" && (!ok || v == 7) {
		t.Errorf("the file was read: %d %v", v, ok)
	}
	if ok && v == 7 {
		t.Error("the file was read")
	}
}
