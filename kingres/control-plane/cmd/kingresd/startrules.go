// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// startNetworkRules writes the stored network access rules at the start of kingresd (apply). While a restore marker is on the server (restoring: a marker that cannot be
// read counts) nothing is written: the restore writes the rules of the restored instances itself, and the system database can be the one of the restore point. The rules
// are then applied once the marker is gone, and again after every interval until that works.
func startNetworkRules(ctx context.Context, wg *sync.WaitGroup, every time.Duration, restoring func() (bool, error), apply func(context.Context) error, log *slog.Logger) {
	held := func() bool {
		on, err := restoring()
		return on || err != nil
	}
	if !held() {
		if err := apply(ctx); err != nil {
			log.Warn("applying the stored network rules", "error", err)
		}
		return
	}
	log.Info("a restore is under way on this server: the stored network rules are applied when it has ended")
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if held() {
				continue
			}
			err := apply(ctx)
			if err == nil {
				log.Info("the stored network rules are applied after the restore")
				return
			}
			log.Warn("applying the stored network rules after the restore", "error", err)
		}
	}()
}
