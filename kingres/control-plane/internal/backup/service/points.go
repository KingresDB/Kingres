// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The operations of the restore points, the runs and the rebuild of the catalogue (contract 0.49.0).

// pickRepository chooses the repository of an operation: the one named, else the default of the cluster, else the only one. It must be ready.
func (s *Service) pickRepository(ctx context.Context, c *pgx.Conn, id *int64) (*catalog.Repository, error) {
	repos, err := catalog.ListRepositories(ctx, c)
	if err != nil {
		return nil, err
	}
	var chosen *catalog.Repository
	switch {
	case id != nil:
		for i := range repos {
			if repos[i].ID == *id {
				chosen = &repos[i]
			}
		}
		if chosen == nil {
			return nil, ErrNotFound
		}
	default:
		for i := range repos {
			if repos[i].ClusterDefault {
				chosen = &repos[i]
			}
		}
		if chosen == nil && len(repos) == 1 {
			chosen = &repos[0]
		}
		if chosen == nil {
			return nil, &ValidationError{"repositoryId", "the cluster has no default repository: name one"}
		}
	}
	if chosen.State != "ready" {
		return nil, fmt.Errorf("%w: %q is %s; probe it first", ErrUnreachable, chosen.Name, chosen.State)
	}
	return chosen, nil
}

// PointRequest is the body of createRestorePoint.
type PointRequest struct {
	RepositoryID *int64 `json:"repositoryId"`
}

// StartRestorePoint starts the task backup.restorepoint: one coordinated restore point, taken into a repository so that its WAL is archived and the point is recorded there.
func (s *Service) StartRestorePoint(ctx context.Context, req PointRequest, trigger string, scheduleID int64, actor string) (task.Task, error) {
	if err := s.needTasks(); err != nil {
		return task.Task{}, err
	}
	var repoID int64
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		chosen, err := s.pickRepository(ctx, c, req.RepositoryID)
		if err != nil {
			return err
		}
		repoID = chosen.ID
		paused, err := catalog.Paused(ctx, c)
		if err != nil {
			return err
		}
		if paused {
			return ErrPaused
		}
		return nil
	})
	if err != nil {
		return task.Task{}, err
	}
	if trigger == "" {
		trigger = "manual"
	}
	return s.Tasks.Start(ctx, jobs.KindRestorePoint, jobs.SubjectPointType, jobs.SubjectPointID, jobs.PointInput{RepositoryID: repoID, Trigger: trigger, ScheduleID: scheduleID}, actor)
}

// StartCatalogRebuild starts the task backup.catalog.rebuild for a repository (the one named, else the default).
func (s *Service) StartCatalogRebuild(ctx context.Context, repositoryID *int64, actor string) (task.Task, error) {
	if err := s.needTasks(); err != nil {
		return task.Task{}, err
	}
	var repoID int64
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		chosen, err := s.pickRepository(ctx, c, repositoryID)
		if err != nil {
			return err
		}
		repoID = chosen.ID
		return nil
	})
	if err != nil {
		return task.Task{}, err
	}
	return s.Tasks.Start(ctx, jobs.KindCatalogRebuild, jobs.SubjectRebuildType, jobs.SubjectRebuildID, jobs.RebuildInput{RepositoryID: repoID}, actor)
}

func restorePointJSON(p catalog.RestorePoint) map[string]any {
	raw := func(b json.RawMessage) any {
		if len(b) == 0 || string(b) == "null" {
			return nil
		}
		return b
	}
	return map[string]any{"id": p.ID, "name": p.Name, "takenAt": p.TakenAt, "trigger": p.Trigger, "scheduleId": p.ScheduleID, "mapVersion": p.MapVersion, "nodes": raw(p.Nodes),
		"moves": raw(p.Moves), "prepared": raw(p.Prepared), "state": p.State, "repositoryId": p.RepositoryID}
}

// RestorePoints lists the restore points, newest first.
func (s *Service) RestorePoints(ctx context.Context, limit int, cursor string) (Page[map[string]any], error) {
	var all []map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		rows, err := catalog.ListRestorePoints(ctx, c)
		for _, r := range rows {
			all = append(all, restorePointJSON(r))
		}
		return err
	})
	if err != nil {
		return Page[map[string]any]{}, err
	}
	return page(all, limit, cursor)
}

// RestorePoint reads one.
func (s *Service) RestorePoint(ctx context.Context, id int64) (map[string]any, error) {
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		r, err := catalog.GetRestorePoint(ctx, c, id)
		if errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		}
		out = restorePointJSON(r)
		return err
	})
	return out, err
}

func runJSON(r catalog.RunRow) map[string]any {
	raw := func(b json.RawMessage) any {
		if len(b) == 0 || string(b) == "null" {
			return nil
		}
		return b
	}
	return map[string]any{"id": r.ID, "taskId": r.TaskID, "trigger": r.Trigger, "scheduleId": r.ScheduleID, "kind": r.Kind, "repositoryId": r.RepositoryID, "restorePointId": r.RestorePointID,
		"state": r.State, "startedAt": r.StartedAt, "finishedAt": r.FinishedAt, "totals": raw(r.Totals), "controlFiles": raw(r.ControlFiles)}
}

// Runs lists the backup runs, newest first.
func (s *Service) Runs(ctx context.Context, limit int, cursor string) (Page[map[string]any], error) {
	var all []map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		rows, err := catalog.ListRuns(ctx, c)
		for _, r := range rows {
			all = append(all, runJSON(r))
		}
		return err
	})
	if err != nil {
		return Page[map[string]any]{}, err
	}
	return page(all, limit, cursor)
}

// Run reads one run with its groups, its restore points and its control-file report.
func (s *Service) Run(ctx context.Context, id int64) (map[string]any, error) {
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		r, err := catalog.GetRun(ctx, c, id)
		if errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		}
		out = runJSON(r)
		return err
	})
	return out, err
}
