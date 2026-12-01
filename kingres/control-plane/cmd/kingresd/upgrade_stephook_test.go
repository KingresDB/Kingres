// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
)

// The hook holds the step that the hold file names, says which step it holds, and lets it go when the file is removed; another step is not held.
func TestTheStepHookHoldsTheNamedStepUntilItIsReleased(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KINGRES_TEST_UPGRADE_SOCKET_DIR", dir)
	t.Cleanup(func() { clusterupgrade.StepHook = nil })
	installUpgradeStepHook("h")
	hold := filepath.Join(dir, "h.hold")
	if err := os.WriteFile(hold, []byte("Migrate"), 0o600); err != nil {
		t.Fatal(err)
	}
	clusterupgrade.StepHook(context.Background(), "Other step") // not held
	done := make(chan struct{})
	go func() { clusterupgrade.StepHook(context.Background(), "Migrate"); close(done) }()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(filepath.Join(dir, "h.at")); string(b) == "Migrate" {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the step was not reported as held")
		}
	}
	select {
	case <-done:
		t.Fatal("the step went on while the hold file existed")
	case <-time.After(300 * time.Millisecond):
	}
	_ = os.Remove(hold)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the step was not released")
	}
}
