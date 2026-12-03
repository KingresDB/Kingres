// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// PausedTasks lists the paused tasks of the failover and restore kinds, for PauseRetry. It reads the table itself: the newest tasks of all kinds may be many.
func (s *Service) PausedTasks(ctx context.Context) ([]PausedTask, error) {
	var out []PausedTask
	err := s.sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT id, kind, subject_id, coalesce(progress->>'detail', ''), updated_at FROM kingres_cp.task
			WHERE state = 'paused' AND kind IN ($1, $2) ORDER BY id`, KindFailover, KindRestore)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t PausedTask
			var at time.Time
			if err := rows.Scan(&t.ID, &t.Kind, &t.Server, &t.Detail, &at); err != nil {
				return err
			}
			t.PausedAt = at
			out = append(out, t)
		}
		return rows.Err()
	})
	return out, err
}

// ResumeAutomatic makes a paused task pending and runs it in the background, as the repeated request does, but it keeps the options that the run already has
// (the request of an operator replaces them) and acts only on the pause that t describes: the update is conditional on its time and its detail, so a task that
// an operator resumed meanwhile, and that paused again for another cause, is left alone. task.ErrNotPaused when the task is not in that pause any more.
func (s *Service) ResumeAutomatic(ctx context.Context, t PausedTask) error {
	eng := s.Engine()
	if eng == nil {
		return problem.New(problem.ServiceUnavailable, "The task engine is not running yet.").WithRetryAfter(5)
	}
	if err := eng.ResumeIf(ctx, t.ID, t.PausedAt, t.Detail); err != nil {
		return err
	}
	s.run(eng, t.ID)
	return nil
}

// EndedDetail is the detail of a pause after the automatic repetitions ended: it says so, then keeps the reason without the mark that announces a repetition.
func EndedDetail(detail, message string) string {
	reason := strings.TrimPrefix(detail, task.TransientPausePrefix)
	return "[automatic repetitions ended] " + message + " " + reason + " Repair the cause, then repeat the request."
}

// EndPauseRepetitions rewrites the detail of the pause that t describes, so that it no longer says that the pause is repeated automatically. It does nothing
// when the task is not in that pause any more.
func (s *Service) EndPauseRepetitions(ctx context.Context, t PausedTask, message string) error {
	eng := s.Engine()
	if eng == nil {
		return nil
	}
	nd := EndedDetail(t.Detail, message)
	if len(nd) > 1000 {
		nd = strings.ToValidUTF8(nd[:1000], "") // a cut inside a character would make the text invalid for the database
	}
	err := eng.SetPausedDetailIf(ctx, t.ID, t.PausedAt, t.Detail, nd)
	if errors.Is(err, task.ErrNotPaused) {
		return nil
	}
	return err
}

// AuditPauseRetry records an event of the repetitions with the server as its resource (actor system).
func (s *Service) AuditPauseRetry(ctx context.Context, t PausedTask, details map[string]any) {
	if s.Audit == nil {
		return
	}
	s.Audit(context.WithoutCancel(ctx), audit.Event{Actor: "system", Source: "system", Action: "autoFailover", ResourceType: "server", ResourceID: t.Server,
		Outcome: audit.OutcomeSuccess, Details: details})
}
