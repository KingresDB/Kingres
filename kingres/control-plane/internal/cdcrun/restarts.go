// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
)

// DefaultMaxRestarts is cdc.runnerMaxRestarts: the restarts of a run after a failure that is not deterministic, in an hour, before the mirror is paused (design section 8).
const DefaultMaxRestarts = 10

// restartWindow is the time the restarts are counted over.
const restartWindow = time.Hour

// restartLimiter counts the failures of one runner in the last hour.
type restartLimiter struct {
	times []time.Time
}

// failed records a failure at now and says whether there have been more than max in the last hour.
func (l *restartLimiter) failed(now time.Time, max int) bool {
	l.times = append(l.times, now)
	i := 0
	for i < len(l.times) && now.Sub(l.times[i]) > restartWindow {
		i++
	}
	l.times = l.times[i:]
	return len(l.times) > max
}

// pauseFailing pauses the mirror whose runner failed too often (or breaks it when a cutover is going: the system cannot pause that), with the last error as the text.
func pauseFailing(ctx context.Context, r *Runner, last error) error {
	to := cdcmirror.Paused
	if m, err := r.Store.GetMirror(ctx, r.MirrorID); err == nil && m.State == "cutover" {
		to = cdcmirror.Broken
	}
	_, err := r.Store.SystemTransition(ctx, r.MirrorID, to, CodeRunnerFailing, coded(CodeRunnerFailing, clip(last.Error())))
	return err
}
