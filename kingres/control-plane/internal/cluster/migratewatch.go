// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
	"log/slog"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
)

// The migration watch (issue 87). MigrateSystem used to run once, at the start of kingresd, and only when the local instance could be started at that moment. A restarted
// server whose group lease is not held yet starts its primary later, when the lease manager holds the lease, and nothing migrated then: a cluster that was moved to a
// new image one server at a time ran without the tables of the new migrations until a start that happened to find the lease at once (which never came). The watch is
// the missing retry. It runs for the life of the service, applies the pending migrations as soon as this server's system database is writable, and checks again every
// MigrateRecheck, so that a system database that moves to this server (a failover of the map group) is migrated too.
const (
	// MigrateRetry is the time between two passes while the last pass failed or the service was not ready.
	MigrateRetry = 5 * time.Second
	// MigrateRecheck is the time between two passes after one that worked.
	MigrateRecheck = time.Minute
	// MigrateAlertAfter is how long the passes must fail in a row before the watch reports that the system database cannot be migrated: a start of a server takes a minute
	// or two until its lease is held, which is not a fault.
	MigrateAlertAfter = 3 * time.Minute
)

// MigrateReport is what the watch tells its owner (the alert about a system database that cannot be migrated).
type MigrateReport struct {
	// Stuck is true when the passes failed for MigrateAlertAfter; false when they work again after that.
	Stuck bool
	// Since is when the first of the failing passes started.
	Since time.Time
	// Err is the last error of a failing pass; nil in the report that ends it.
	Err error
}

// RunMigrateWatch applies the pending migrations of the system database of this server until ctx ends. report is called when the passes begin to fail for good
// (Stuck) and when they work again (not Stuck); it may be nil. A report that returns an error (the alert could not be written, for example while the instance is down) is
// made again on the next pass until it succeeds: the watch counts a report as made only after it was written.
func (s *Service) RunMigrateWatch(ctx context.Context, report func(context.Context, MigrateReport) error) {
	if !s.Enabled() {
		return
	}
	runMigrateWatch(ctx, migrateWatch{
		retry: MigrateRetry, recheck: MigrateRecheck, alertAfter: MigrateAlertAfter, now: time.Now, log: s.log, report: report,
		pass: func(ctx context.Context) error {
			if s.setup.State() == setup.Uninitialized {
				return nil // the setup (init or join) migrates by itself
			}
			return s.MigrateSystem(ctx)
		},
	})
}

type migrateWatch struct {
	retry, recheck, alertAfter time.Duration
	now                        func() time.Time
	log                        *slog.Logger
	report                     func(context.Context, MigrateReport) error
	pass                       func(context.Context) error
}

func runMigrateWatch(ctx context.Context, w migrateWatch) {
	var since time.Time
	// stuck: the failure has lasted past alertAfter, so the alert is wanted. raised: it was written. The clear after the end of the failure is made until it is written
	// too (the instance can be down, or a standby after a failover, at the moment of the first try).
	stuck, raised := false, false
	failures := 0
	for {
		pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err := w.pass(pctx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		wait := w.recheck
		if err != nil {
			wait = w.retry
			failures++
			if since.IsZero() {
				since = w.now()
			}
			if w.log != nil && (failures == 1 || failures%12 == 0) {
				w.log.Warn("the system database could not be migrated yet; the next pass tries again", "error", err, "since", since.UTC().Format(time.RFC3339))
			}
			if !stuck && w.now().Sub(since) >= w.alertAfter {
				stuck = true
			}
			if stuck && !raised && w.report != nil {
				raised = w.report(ctx, MigrateReport{Stuck: true, Since: since, Err: err}) == nil
			}
		} else {
			if failures > 0 && w.log != nil {
				w.log.Info("the system database is migrated", "failedPasses", failures)
			}
			failures = 0
			if stuck {
				if w.report == nil || w.report(ctx, MigrateReport{Since: since}) == nil {
					since, stuck, raised = time.Time{}, false, false
				} else {
					wait = w.retry
				}
			} else {
				since = time.Time{}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
