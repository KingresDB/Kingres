// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// wireWarmup connects Warm-up (phase 20) to the scheduler of the manager leader. A write of the settings reconciles the gated jobs on the
// leader that stored it (the keeper job, when it exists, is gated by the settings and is dormant while they read off). Nothing is added
// to the scheduler here: the jobs of the phase are registered by the parts that build them, each with a Gate that reads the settings.
func wireWarmup(sched *scheduler.Scheduler, o *ops.Ops, log *slog.Logger) {
	o.OnWarmupChange = func(ctx context.Context, before, after warmup.Settings) {
		log.Info("the settings of Warm-up changed", "generation", after.Generation, "enabled", after.Enabled)
		sched.Reconcile(ctx)
	}
}
