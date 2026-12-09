// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"fmt"
	"os"
	"time"
)

// OutsideWriteBytes is how much the outside_write mutant writes: well above
// the OutsideWriteLimit of the watcher (200 MB), so that the run itself, and
// not the noise of the machine, is plainly the cause of the fall of free space.
const OutsideWriteBytes = 512 << 20

// WriteOutside is the outside_write mutant of the self-test: the run's own
// process writes total bytes to path (which must be outside the budget file
// system), 4 MiB at a time with a sync after each, until the context ends or
// the bytes are written, and then removes the file. The watcher must stop the
// run with outside_write while it writes; if it does not, the check of the
// watcher is broken.
func WriteOutside(ctx context.Context, path string, total int64) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("outside_write mutant: %w", err)
	}
	defer func() { _ = f.Close(); _ = os.Remove(path) }()
	chunk := make([]byte, 4<<20)
	for i := range chunk {
		chunk[i] = byte(i*31 + 7) // not zeros: a sparse or compressing layer must not hide it
	}
	for written := int64(0); written < total; written += int64(len(chunk)) {
		if ctx.Err() != nil {
			return nil
		}
		if _, err := f.Write(chunk); err != nil {
			return fmt.Errorf("outside_write mutant: %w", err)
		}
		if err := f.Sync(); err != nil {
			return fmt.Errorf("outside_write mutant: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(40 * time.Millisecond):
		}
	}
	return nil
}
