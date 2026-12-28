// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// firstBackupEvery is how often the manager leader looks for a restore that still owes its first full backup.
const firstBackupEvery = 15 * time.Second

// startFirstBackups starts, on the manager leader, the full backup that a restore owes once its task has ended (jobs.StartFirstBackups).
func (p *backupParts) startFirstBackups(ctx context.Context, wg *sync.WaitGroup, isLeader func(ctx context.Context) bool, log *slog.Logger) {
	retryAfterRoles(ctx, wg, firstBackupEvery, func(bg context.Context) {
		if !isLeader(bg) {
			return
		}
		c, cancel := context.WithTimeout(bg, completeGroupsTimeout)
		defer cancel()
		ids, err := p.tasks.StartFirstBackups(c)
		if len(ids) > 0 {
			log.Info("started the first full backup after a restore", "tasks", ids)
		}
		if err != nil {
			log.Debug("the first full backup after a restore is not started yet", "error", err)
		}
	})
}
