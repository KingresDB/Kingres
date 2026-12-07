// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"os"
	"runtime"
	"testing"
	"time"
)

// tempDir is t.TempDir for a test that makes many fresh files: on Windows a virus scanner may hold a new file for a moment, so the removal of the directory is
// tried again for a bounded time (about 5 s) before it fails the test. On other systems it is removed once, and a failure is a failure.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "secretstore")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		tries := 1
		if runtime.GOOS == "windows" {
			tries = 100
		}
		var err error
		for i := 0; i < tries; i++ {
			if err = os.RemoveAll(dir); err == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Errorf("remove %s: %v", dir, err)
	})
	return dir
}
