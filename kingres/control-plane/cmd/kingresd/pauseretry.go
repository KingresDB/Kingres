// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"strconv"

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

func (p *pauseRetryPorts) isLeader(ctx context.Context) bool {
	id, err := p.leaders.Get(ctx)
	return err == nil && id == p.self
}

func (p *pauseRetryPorts) Paused(ctx context.Context) ([]failover.PausedTask, error) {
	if !p.isLeader(ctx) {
		return nil, failover.ErrAutoNotLeader
	}
	return p.fos.PausedTasks(ctx)
}

// Resume asks for the leadership again right before the call: the list was read some time ago, and a server that lost the leadership since must not resume.
func (p *pauseRetryPorts) Resume(ctx context.Context, t failover.PausedTask) error {
	if !p.isLeader(ctx) {
		return failover.ErrAutoNotLeader
	}
	return p.fos.ResumeAutomatic(ctx, t)
}

// Audit uses the action autoFailover (actor system, resource the server) with the task and the number of the repetition in the details: no new action name, so no
// change of the contract.
func (p *pauseRetryPorts) Audit(ctx context.Context, t failover.PausedTask, details map[string]any) {
	p.fos.AuditPauseRetry(ctx, t, details)
}

// alertSubject is the subject of the alert that the give-up raises when the step's own alert is not open (the step's alerts have one subject per group).
func alertSubject(t failover.PausedTask) string {
	return "server:" + t.Server + "|task:" + strconv.FormatInt(t.ID, 10)
}

// GiveUp rewrites the detail of the pause, so that the reason no longer says it is repeated, and puts the text on the open alert failoverBlocked of the server
// (raised by the step that paused, one per group). When none is open it raises one of its own.
func (p *pauseRetryPorts) GiveUp(ctx context.Context, t failover.PausedTask, message string) {
	if err := p.fos.EndPauseRepetitions(ctx, t, message); err != nil {
		p.log.Warn("failover paused task: rewriting the detail", "task", t.ID, "error", err)
	}
	text := "Task " + strconv.FormatInt(t.ID, 10) + " of server " + t.Server + " stays paused. " + message + " Repair what the reason of the task names, then repeat the failover request."
	err := p.mf.pl.sys(ctx, func(c *pgx.Conn) error {
		tag, err := c.Exec(ctx, `UPDATE kingres_cp.alert SET message = $2::text || ' ' || message WHERE kind = 'failoverBlocked' AND cleared_at IS NULL AND starts_with(subject, $1::text)`,
			"server:"+t.Server+"|", text)
		if err != nil || tag.RowsAffected() > 0 {
			return err
		}
		p.mf.pl.Alert(ctx, "failoverBlocked", "critical", alertSubject(t), text, true)
		return nil
	})
	if err != nil {
		p.log.Warn("failover paused task: updating the alert", "error", err)
	}
}

// Settled ends the alert that GiveUp raised itself (a no-op when it raised none).
func (p *pauseRetryPorts) Settled(ctx context.Context, t failover.PausedTask) {
	p.mf.pl.Alert(ctx, "failoverBlocked", "critical", alertSubject(t), "", false)
}

func (p *pauseRetryPorts) Log(msg string, kv ...any) { p.log.Info(msg, kv...) }
