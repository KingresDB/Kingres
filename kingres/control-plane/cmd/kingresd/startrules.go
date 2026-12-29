// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// startNetworkRules writes the stored network access rules at the start of kingresd (apply). While a restore marker is on the server (restoring: a marker that cannot be
// read counts) nothing is written: the restore writes the rules of the restored instances itself, and the system database can be the one of the restore point. The rules
// are then applied once the marker is gone. An error is tried again after a pause that grows from every to longest (the first instance of a server can stay
// unavailable for long), and is logged the first time and then every tenth time. No stored rules is an end: the server keeps the rules that it has.
func startNetworkRules(ctx context.Context, wg *sync.WaitGroup, every, longest time.Duration, restoring func() (bool, error), apply func(context.Context) error, log *slog.Logger) {
	held := func() bool {
		on, err := restoring()
		return on || err != nil
	}
	nothing := func(err error) bool {
		if !errors.Is(err, ops.ErrNoStoredRules) {
			return false
		}
		log.Info("no network access rules are stored for this server to write: its instances keep the rules that they have")
		return true
	}
	if !held() {
		if err := apply(ctx); err != nil && !nothing(err) {
			log.Warn("applying the stored network rules", "error", err)
		}
		return
	}
	log.Info("a restore is under way on this server: the stored network rules are applied when it has ended")
	wg.Add(1)
	go func() {
		defer wg.Done()
		pause, failed := every, 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
			if held() {
				pause = every
				continue
			}
			err := apply(ctx)
			if err == nil {
				log.Info("the stored network rules are applied after the restore")
				return
			}
			if nothing(err) {
				return
			}
			if failed%10 == 0 {
				log.Warn("applying the stored network rules after the restore; it is tried again", "error", err)
			}
			failed++
			pause = min(2*pause, longest)
		}
	}()
}
