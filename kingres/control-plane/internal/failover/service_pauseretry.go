// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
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
// (the request of an operator replaces them). task.ErrNotPaused when the task is not paused any more.
func (s *Service) ResumeAutomatic(ctx context.Context, id int64) error {
	eng := s.Engine()
	if eng == nil {
		return problem.New(problem.ServiceUnavailable, "The task engine is not running yet.").WithRetryAfter(5)
	}
	if err := eng.Resume(ctx, id); err != nil {
		return err
	}
	s.run(eng, id)
	return nil
}
