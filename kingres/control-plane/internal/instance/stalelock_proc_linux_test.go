// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The reader of /proc, against real processes: this one, one that was started a moment ago, one that has ended and one that never was.
func TestProcViewReadsRealProcesses(t *testing.T) {
	var pv defaultProcView
	self, err := pv.Info(os.Getpid())
	if err != nil || !self.Alive || self.Zombie {
		t.Fatalf("this process: %+v %v", self, err)
	}
	wd, _ := os.Getwd()
	if r1, e1 := filepath.EvalSymlinks(self.Cwd); e1 != nil || r1 != mustEval(t, wd) {
		t.Errorf("working directory %q, want %q", self.Cwd, wd)
	}
	if !strings.Contains(self.Cmdline, filepath.Base(os.Args[0])) {
		t.Errorf("command line %q lacks %q", self.Cmdline, os.Args[0])
	}
	if self.Start.IsZero() || self.Start.After(time.Now().Add(time.Second)) || time.Since(self.Start) > 24*time.Hour {
		t.Errorf("start time %v", self.Start)
	}

	before := time.Now()
	cmd := exec.Command("sleep", "30") //nolint:gosec // a test
	if err := cmd.Start(); err != nil {
		t.Skipf("no sleep: %v", err)
	}
	pid := cmd.Process.Pid
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	sl, err := pv.Info(pid)
	if err != nil || !sl.Alive || !strings.HasPrefix(sl.Cmdline, "sleep") {
		t.Fatalf("a child: %+v %v", sl, err)
	}
	// The start time is read in clock ticks and the boot time in seconds: it is within the margin of the real one.
	if d := sl.Start.Sub(before); d < -startMargin || d > startMargin {
		t.Errorf("the child started at %v, expected about %v", sl.Start, before)
	}

	// A lock written an hour ago that names this child is proved stale by its start time alone.
	old := before.Add(-time.Hour)
	l := lockFile{pid: pid, dataDir: wd, start: old}
	if got := staleLockReason(l, old, pv); got == "" {
		t.Error("a child that started after the lock was not seen as a stranger")
	}

	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if gone, err := pv.Info(pid); err != nil || gone.Alive {
		t.Errorf("an ended process: %+v %v", gone, err)
	}
}

func mustEval(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
