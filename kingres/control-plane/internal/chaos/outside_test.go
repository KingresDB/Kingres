// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteOutsideWritesAndRemoves(t *testing.T) {
	p := filepath.Join(t.TempDir(), "outside.bin")
	if err := WriteOutside(context.Background(), p, 9<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("the file is not removed: %v", err)
	}
}

func TestWriteOutsideStopsWhenTheContextEnds(t *testing.T) {
	p := filepath.Join(t.TempDir(), "outside.bin")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := WriteOutside(ctx, p, 1<<40); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("it did not stop at the end of the context")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("the file is not removed: %v", err)
	}
}

func TestWriteOutsideReportsAnUnwritablePath(t *testing.T) {
	if err := WriteOutside(context.Background(), filepath.Join(t.TempDir(), "no", "such", "dir", "f"), 1<<20); err == nil {
		t.Errorf("an unwritable path must be an error")
	}
}
