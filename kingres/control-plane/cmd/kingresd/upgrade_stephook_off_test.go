// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !kingres_testhooks

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
)

// A product build never installs the hook that holds a step.
func TestAProductBuildNeverHoldsAStep(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KINGRES_TEST_UPGRADE_SOCKET_DIR", dir)
	_ = os.WriteFile(filepath.Join(dir, "h.hold"), []byte("*"), 0o600)
	installUpgradeStepHook("h")
	if clusterupgrade.StepHook != nil {
		t.Error("the hook was installed")
	}
}
