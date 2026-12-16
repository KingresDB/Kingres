// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// completeGroupsTimeout bounds one completion of the archives that wait for their group.
const completeGroupsTimeout = 30 * time.Second

// afterRolesRunner makes the hook that runs after the role files were read from the catalog (the lease round calls it while it renews the leases). The completion of the
// archives of instances that wait for their group reads the system identifier of each of them from PostgreSQL, which can be slow, so it must not run inside the renewal: it runs
// in a goroutine of its own under a time limit, one at a time (a call that comes while one still runs is skipped: the next round asks again).
func afterRolesRunner(bg context.Context, wg *sync.WaitGroup, limit time.Duration, complete func(context.Context) ([]int, error), log *slog.Logger) func(context.Context) {
	var running atomic.Bool
	return func(context.Context) {
		if !running.CompareAndSwap(false, true) {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer running.Store(false)
			ctx, cancel := context.WithTimeout(bg, limit)
			defer cancel()
			done, err := complete(ctx)
			if err != nil {
				log.Warn("the archive of an instance that waited for its group could not be completed", "error", err)
			}
			if len(done) > 0 {
				log.Info("the archive of an instance now has its group", "instances", done)
			}
		}()
	}
}
