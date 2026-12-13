// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// The lock of a watchdog lives as long as the process (found in 0.4.0: after a few minutes the garbage collector closed the unreferenced file, the lock was released, kingresd
// no longer saw a watchdog, and a failover was refused with "No watchdog runs" while the watchdog was running).
func TestWatchdogLockSurvivesGarbageCollection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchdog.lock")
	if !takeLock(path) {
		t.Fatal("the first lock was not taken")
	}
	for i := 0; i < 5; i++ {
		runtime.GC()
		time.Sleep(20 * time.Millisecond) // the finalizers run on their own goroutine
	}
	if lockIsFree(path) {
		t.Fatal("the lock was released while the watchdog still runs")
	}
}

// lockIsFree says whether another descriptor can take the lock now.
func lockIsFree(path string) bool {
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return false
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return true
}
