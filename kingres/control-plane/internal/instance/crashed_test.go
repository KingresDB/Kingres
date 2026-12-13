// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A postmaster that was killed leaves its lock file with a process that is gone: that is a crash. Every other state is not: no lock file (an orderly end or
// never started), a live process (running, stopping, or a process id that something else uses now), a lock that is not whole, and a system that cannot
// look at processes.
func TestCrashedNeedsALockWhoseProcessIsGone(t *testing.T) {
	m, data, _ := staleMgr(t, nil, fakeShm{})
	// pg_ctl status says "not running" (exit 3) unless the process of the lock is alive.
	notRunning := exec.Command("sh", "-c", "exit 3").Run()
	var ee *exec.ExitError
	if !errors.As(notRunning, &ee) || ee.ExitCode() != 3 {
		t.Skipf("cannot make an exit status 3: %v", notRunning)
	}
	m.runner = func(_ context.Context, prog string, args ...string) (string, error) {
		if prog == "pg_ctl" && len(args) > 0 && args[0] == "status" {
			return "pg_ctl: no server running", notRunning
		}
		return "", errors.New("unexpected " + prog)
	}
	pidFile := filepath.Join(data, "postmaster.pid")
	set := func(procs fakeProcs, text string) {
		t.Helper()
		m.procs = procs
		if text == "" {
			_ = os.Remove(pidFile)
			return
		}
		if err := os.WriteFile(pidFile, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		procs   fakeProcs
		text    string
		crashed bool
	}{
		{"no lock file: an orderly end", fakeProcs{}, "", false},
		{"the lock of a killed postmaster, its process gone", fakeProcs{}, lockText(48, data, lockTime), true},
		{"the lock of a killed postmaster, its process a zombie", fakeProcs{48: {Alive: true, Zombie: true}}, lockText(48, data, lockTime), true},
		{"a live postmaster", fakeProcs{48: {Alive: true, Exe: "/opt/kingres/bin/postgres", Cmdline: "postgres -D " + data, Cwd: data}}, lockText(48, data, lockTime), false},
		{"a process id that something else uses now", fakeProcs{48: {Alive: true, Exe: "/usr/sbin/cron", Cmdline: "cron -f"}}, lockText(48, data, lockTime), false},
		{"a lock that is not whole", fakeProcs{}, "48\n", false},
		{"no process table", fakeProcs{-1: {}}, lockText(-1, data, lockTime), false},
	} {
		set(c.procs, c.text)
		got, err := m.Crashed(ctx, 1)
		if err != nil || got != c.crashed {
			t.Errorf("%s: Crashed = %v, %v; want %v", c.name, got, err, c.crashed)
		}
	}
	// The look changes nothing: the lock of a crashed instance is still there for the start to deal with.
	set(fakeProcs{}, lockText(48, data, lockTime))
	if _, err := m.Crashed(ctx, 1); err != nil || !exists(pidFile) {
		t.Fatalf("the lock of a crashed instance was touched: %v", err)
	}
	// An instance that is not managed here is an error, not a crash.
	if _, err := m.Crashed(ctx, 77); err == nil {
		t.Fatal("an unknown instance must be an error")
	}
}
