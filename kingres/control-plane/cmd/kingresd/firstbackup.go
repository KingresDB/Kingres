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
	refused := "" // the refusal that was logged: it is said once, not at every try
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
		switch {
		case err == nil:
			refused = ""
		case err.Error() != refused:
			refused = err.Error()
			log.Warn("the first full backup after a restore is not started yet; it is tried again", "error", err)
		}
	})
}
