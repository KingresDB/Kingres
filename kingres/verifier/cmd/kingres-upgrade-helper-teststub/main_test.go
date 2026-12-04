// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The free space that the test helper sees is the number in the file while the file exists.
func TestTheFreeSpaceFollowsTheFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "free")
	free := freeFrom(f)
	_ = os.WriteFile(f, []byte("4096\n"), 0o600)
	if n, err := free(t.TempDir()); err != nil || n != 4096 {
		t.Errorf("%d %v", n, err)
	}
	_ = os.Remove(f)
	if n, err := free(t.TempDir()); err == nil && n == 4096 {
		t.Error("the answer stayed after the file was removed")
	}
}
