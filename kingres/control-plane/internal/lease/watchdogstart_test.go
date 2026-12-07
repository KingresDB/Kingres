// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Review M1 of 0.3.1: a watchdog is started only after the file it reads was written. A watchdog started beside a stale file counts a fresh validity from
// "seq changed" and could outlive the real lease. The stub of the start reads the file at the moment of the call.
func TestAWatchdogIsStartedOnlyAfterItsFileWasWritten(t *testing.T) {
	ctx := context.Background()
	t.Run("afterAcquired writes first", func(t *testing.T) {
		r := newRig(t, []string{"a"}, true)
		wf := filepath.Join(r.dir, "instance", "lease.json")
		if err := os.MkdirAll(filepath.Dir(wf), 0o700); err != nil {
			t.Fatal(err)
		}
		r.m.c.WatchdogFile = wf
		var lastSeq uint64
		starts := 0
		r.m.c.EnsureWatchdog = func() {
			starts++
			f := readWD(t, wf) // the file must exist and be new at the moment the watchdog is started
			if f.Seq == lastSeq || f.ValidMs <= 0 {
				t.Errorf("the watchdog was started beside a file that was not written for it: %+v (last seq %d)", f, lastSeq)
			}
			lastSeq = f.Seq
		}
		r.m.Renew(ctx)
		if starts == 0 {
			t.Fatal("no watchdog was started")
		}
	})
	t.Run("a file that cannot be written starts no watchdog", func(t *testing.T) {
		r := newRig(t, []string{"a"}, true)
		// the directory of the file does not exist and cannot be made: the path runs through a regular file
		blocker := filepath.Join(r.dir, "blocker")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		r.m.c.WatchdogFile = filepath.Join(blocker, "lease.json")
		starts := 0
		r.m.c.EnsureWatchdog = func() { starts++ }
		r.m.Renew(ctx)
		if !r.m.Holds(1) {
			t.Fatal("the lease must be held for this test to mean anything")
		}
		if starts != 0 {
			t.Fatalf("the watchdog was started %d times although its file could not be written", starts)
		}
	})
	t.Run("a group with no watchdog file path starts none", func(t *testing.T) {
		r := newRig(t, []string{"a"}, true)
		starts := 0
		r.m.c.EnsureWatchdog = func() { starts++ }
		r.m.Renew(ctx)
		if starts != 0 {
			t.Fatalf("started %d times with no file to write", starts)
		}
	})
}
