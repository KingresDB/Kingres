// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// Writers of the same file use temporary names of their own, so none of them renames another's half-written file, and nothing is left.
func TestWriteDurableWritersDoNotShareATemporaryFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a rename over a file that is open fails on Windows; the product runs on Linux")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, TransferFile)
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := writeDurable(path, []byte(strings.Repeat(fmt.Sprintf("%02d", i), 5000))); err != nil {
				t.Errorf("writer %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	b, err := os.ReadFile(path)
	if err != nil || len(b) != 10000 {
		t.Fatalf("the file is %d bytes (%v): a mix of two writers?", len(b), err)
	}
	for i := 2; i < len(b); i += 2 {
		if b[i] != b[0] || b[i+1] != b[1] {
			t.Fatalf("the file holds parts of two writers")
		}
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("mode %v", fi.Mode())
	}
}
