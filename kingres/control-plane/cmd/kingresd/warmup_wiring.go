// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// wireWarmup connects Warm-up (phase 20) to the scheduler of the manager leader. A write of the settings reconciles the gated jobs on the
// leader that stored it (the keeper job, when it exists, is gated by the settings and is dormant while they read off). Nothing is added
// to the scheduler here but the keeper, whose passes are built in a later step.
func wireWarmup(sched *scheduler.Scheduler, o *ops.Ops, log *slog.Logger) error {
	o.OnWarmupChange = func(ctx context.Context, before, after warmup.Settings) {
		log.Info("the settings of Warm-up changed", "generation", after.Generation, "enabled", after.Enabled)
		sched.Reconcile(ctx)
	}
	// The keeper is a gated job: dormant while the master switch and the keeper switch do not both read on (no goroutine, no timer, no pass).
	// Its period is the default of keeper.probeSeconds: the scheduler fixes it when a loop starts, and a change of the setting reaches it through
	// the Reconcile of the write.
	pass := func(ctx context.Context, _ scheduler.Term, _ warmup.Settings) error {
		_, err := o.Warmup().CheckBindings(ctx, o.WarmupInspector())
		return err
	}
	return sched.Add(warmup.KeeperJob(o.Warmup().Reader, 30*time.Second, sched.Reconcile, pass))
}
