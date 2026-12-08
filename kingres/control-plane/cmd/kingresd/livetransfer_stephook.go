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

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// installLiveStepHook lets a cluster test hold a step of a live transfer where the step is about to open its secrets. In the build of the cluster tests (the tag
// kingres_testhooks, which a release is never built with) and when KINGRES_TEST_LIVE_STEP_DIR names a directory, a step whose name is in the file <dir>/live.hold (or the file
// holds "*") writes its name to <dir>/live.at and waits until the hold file is removed (or the process is killed); without the file nothing is held.
func installLiveStepHook() {
	dir := os.Getenv("KINGRES_TEST_LIVE_STEP_DIR")
	if dir == "" {
		return
	}
	hold, at := filepath.Join(dir, "live.hold"), filepath.Join(dir, "live.at")
	livetransfer.StepHook = func(ctx context.Context, step livetransfer.StepID) {
		b, err := os.ReadFile(hold)
		if err != nil {
			return
		}
		if w := strings.TrimSpace(string(b)); w != "*" && w != string(step) {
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
