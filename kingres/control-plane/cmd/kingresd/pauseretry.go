// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/leader"
)

// pauseRetryPorts connects the loop that repeats a failover paused for a connection (failover.PauseRetry, ADR 0061) to the service and the cluster.
type pauseRetryPorts struct {
	mf      *mapFailover
	fos     *failover.Service
	leaders *leader.Resolver
	self    string
	log     *slog.Logger
}

// newPauseRetry builds the loop. It does nothing on a server that is not the manager leader.
func newPauseRetry(mf *mapFailover, fos *failover.Service, leaders *leader.Resolver, self string, log *slog.Logger) *failover.PauseRetry {
	return &failover.PauseRetry{P: &pauseRetryPorts{mf: mf, fos: fos, leaders: leaders, self: self, log: log}}
}

func (p *pauseRetryPorts) Paused(ctx context.Context) ([]failover.PausedTask, error) {
	id, err := p.leaders.Get(ctx)
	if err != nil || id != p.self {
		return nil, failover.ErrAutoNotLeader
	}
	return p.fos.PausedTasks(ctx)
}

func (p *pauseRetryPorts) Resume(ctx context.Context, id int64) error {
	return p.fos.ResumeAutomatic(ctx, id)
}

// Audit uses the action autoFailover (actor system) with the task and the number of the repetition in the details: no new action name, so no change of the contract.
func (p *pauseRetryPorts) Audit(ctx context.Context, taskID int64, details map[string]any) {
	p.mf.pl.Audit(ctx, "autoFailover", 0, details)
}

func (p *pauseRetryPorts) Log(msg string, kv ...any) { p.log.Info(msg, kv...) }

// Alert says on the open alert failoverBlocked of the server (raised by the step that paused, one per group) that the repetitions ended: it changes the text of
// that alert, so that the alert that the repeated step ends when it succeeds is the same one and no alert is left behind.
func (p *pauseRetryPorts) Alert(ctx context.Context, server, message string) {
	err := p.mf.pl.sys(ctx, func(c *pgx.Conn) error {
		_, err := c.Exec(ctx, `UPDATE kingres_cp.alert SET message = $2::text || ' ' || message WHERE kind = 'failoverBlocked' AND cleared_at IS NULL AND starts_with(subject, $1::text)`,
			"server:"+server+"|", message)
		return err
	})
	if err != nil {
		p.log.Warn("failover paused task: updating the alert", "error", err)
	}
}
