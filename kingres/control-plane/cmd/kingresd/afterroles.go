// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/switcher"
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

// completeGroupsRetryEvery is how often kingresd asks again, besides the lease round, for the archives that wait for their group. Without it a group
// that no lease round names (a join that failed half way, a lease round that does not run) leaves the archive refusing WAL until pg_wal is full.
const completeGroupsRetryEvery = 5 * time.Minute

// retryAfterRoles calls hook once at the start of kingresd and then every interval until bg ends. The hook skips a call while one runs, so this never piles up work.
func retryAfterRoles(bg context.Context, wg *sync.WaitGroup, interval time.Duration, hook func(context.Context)) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		hook(bg)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-bg.Done():
				return
			case <-t.C:
				hook(bg)
			}
		}
	}()
}

// healArchiveSettings returns the hook that makes the archive settings of every instance belong to it (switcher.Heal: releases up to 0.5.6 gave an instance that was made
// again the block of another one). retryAfterRoles runs it at the start of kingresd and then every few minutes; it reads the system identifier of each instance, so it is
// not tied to the lease round.
func healArchiveSettings(s *switcher.Switcher, log *slog.Logger) func(context.Context) {
	return func(bg context.Context) {
		ctx, cancel := context.WithTimeout(bg, completeGroupsTimeout)
		defer cancel()
		healed, err := s.Heal(ctx)
		if err != nil {
			log.Warn("the archive settings of an instance could not be checked", "error", err)
		}
		if len(healed) > 0 {
			log.Info("the archive settings of instances were written", "instances", healed)
		}
	}
}
