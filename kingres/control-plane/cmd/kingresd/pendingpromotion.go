// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

// endPendingPromotion cancels a pg_promote that may still be waiting in the standby id and says whether the directory is a standby still.
// pg_promote that ran out of its time has been sent all the same: an instance that is in recovery now can be promoted a moment later. The
// instance is stopped first (the postmaster forgets the request when it starts), then the directory is looked at, as lease.Manager's
// RevertUnpromoted does. false means that it was promoted. The caller holds the lifecycle lock.
func endPendingPromotion(ctx context.Context, r lease.Reverter, id int, log *slog.Logger) (bool, error) {
	up, err := r.Running(ctx, id)
	if err != nil {
		return false, err
	}
	if up {
		if err := r.Stop(ctx, id); err != nil {
			return false, err
		}
	}
	standby := r.StandbySignal(id)
	if standby {
		if err := r.MakeStandby(id); err != nil {
			return false, err
		}
	}
	if up {
		if err := r.Start(ctx, id); err != nil {
			// What it is has been established; it is started again by what keeps the instances running.
			log.Warn("starting the instance again after its promotion was ended", "instance", id, "error", err)
		}
	}
	return standby, nil
}
