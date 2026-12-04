// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
)

// installUpgradeStepHook lets a cluster test hold a run at a named step. In the build of the cluster tests (the tag kingres_testhooks, which a release is never built with) and
// when KINGRES_TEST_UPGRADE_SOCKET_DIR names a directory, a step whose name is in the file <dir>/<host>.hold (or the file holds "*") writes its name to <dir>/<host>.at and waits
// until the hold file is removed; the test then kills this process, or lets the step go on. Without the file nothing is held.
func installUpgradeStepHook(host string) {
	dir := os.Getenv("KINGRES_TEST_UPGRADE_SOCKET_DIR")
	if dir == "" {
		return
	}
	hold, at := filepath.Join(dir, host+".hold"), filepath.Join(dir, host+".at")
	clusterupgrade.StepHook = func(ctx context.Context, step string) {
		b, err := os.ReadFile(hold)
		if err != nil {
			return
		}
		if w := strings.TrimSpace(string(b)); w != "*" && w != step {
			return
		}
		_ = os.WriteFile(at, []byte(step), 0o600)
		for {
			if _, err := os.Stat(hold); err != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
}
