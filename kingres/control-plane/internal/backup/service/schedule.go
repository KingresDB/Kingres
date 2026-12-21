// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The schedules of backup runs, expiries and restore points (design 11.1): the administrator's reading and writing of the rows. The tick that starts them is
// internal/backup/schedule.

// ErrIntervalTooShort is 422 schedule_interval_too_short.
var ErrIntervalTooShort = schedule.ErrIntervalTooShort

// ScheduleRequest is the body of createBackupSchedule and updateBackupSchedule.
type ScheduleRequest struct {
	Name         string          `json:"name"`
	Enabled      *bool           `json:"enabled"`
	Cron         string          `json:"cron"`
	Timezone     string          `json:"timezone"`
	Kind         string          `json:"kind"`
	RepositoryID *int64          `json:"repositoryId"`
	Options      json.RawMessage `json:"options"`
}

// scheduleOptions are the options a schedule may carry; an unknown name is refused.
type scheduleOptions struct {
	FallbackToFull bool `json:"fallbackToFull"`
}

func scheduleJSON(s catalog.Schedule) map[string]any {
	m := map[string]any{"id": s.ID, "name": s.Name, "enabled": s.Enabled, "cron": s.Cron, "timezone": s.Timezone, "kind": s.Kind, "repositoryId": s.RepositoryID,
		"options": json.RawMessage(s.Options), "nextRunAt": s.NextRunAt, "lastRunAt": s.LastRunAt, "lastTaskId": s.LastRunID, "lastSkip": nil, "lastSkipAt": s.LastSkipAt}
	if s.LastSkip != "" {
		m["lastSkip"] = s.LastSkip
	}
	return m
}

// build validates a request and returns the row (without id). now is the time the first due time is counted from.
func (s *Service) buildSchedule(ctx context.Context, c *pgx.Conn, req ScheduleRequest, now time.Time) (catalog.Schedule, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 63 || strings.ContainsAny(name, "\x00\n\r\t") {
		return catalog.Schedule{}, &ValidationError{"name", "the name is 1 to 63 characters, on one line"}
	}
	if req.Kind == "" {
		return catalog.Schedule{}, &ValidationError{"kind", "the kind of a schedule is full, incremental, restorePoint or expire"}
	}
	tz := req.Timezone
	if tz == "" {
		tz = "UTC"
	}
	v, err := schedule.Validate(req.Kind, req.Cron, tz, now)
	switch {
	case errors.Is(err, schedule.ErrIntervalTooShort):
		return catalog.Schedule{}, err
	case err != nil:
		field := "cron"
		if strings.Contains(err.Error(), "time zone") {
			field = "timezone"
		} else if strings.Contains(err.Error(), "the kind") {
			field = "kind"
		}
		return catalog.Schedule{}, &ValidationError{field, err.Error()}
	}
	opts := req.Options
	if len(opts) == 0 || string(opts) == "null" {
		opts = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(strings.NewReader(string(opts)))
	dec.DisallowUnknownFields()
	var o scheduleOptions
	if err := dec.Decode(&o); err != nil {
		return catalog.Schedule{}, &ValidationError{"options", "the options of a schedule are fallbackToFull only: " + err.Error()}
	}
	if o.FallbackToFull && req.Kind != schedule.KindIncremental {
		return catalog.Schedule{}, &ValidationError{"options", "fallbackToFull belongs to an incremental schedule"}
	}
	if req.RepositoryID != nil {
		if req.Kind == schedule.KindRestorePoint {
			return catalog.Schedule{}, &ValidationError{"repositoryId", "a restore point is not taken into a repository"}
		}
		if _, err := catalog.GetRepository(ctx, c, *req.RepositoryID); errors.Is(err, catalog.ErrNotFound) {
			return catalog.Schedule{}, &ValidationError{"repositoryId", "no such repository"}
		} else if err != nil {
			return catalog.Schedule{}, err
		}
	}
	enabled := req.Enabled == nil || *req.Enabled
	row := catalog.Schedule{Name: name, Enabled: enabled, Cron: strings.Join(strings.Fields(req.Cron), " "), Timezone: tz, Kind: req.Kind, RepositoryID: req.RepositoryID, Options: opts}
	if enabled {
		next := v.NextAfter(now)
		row.NextRunAt = &next
	}
	return row, nil
}

func scheduleErr(err error) error {
	if err != nil && (strings.Contains(err.Error(), "backup_schedule_name_key") || strings.Contains(err.Error(), "23505")) {
		return fmt.Errorf("%w: a schedule has that name", ErrConflict)
	}
	return err
}

// Schedules lists the schedules.
func (s *Service) Schedules(ctx context.Context, limit int, cursor string) (Page[map[string]any], error) {
	var all []map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		rows, err := catalog.ListSchedules(ctx, c)
		for _, r := range rows {
			all = append(all, scheduleJSON(r))
		}
		return err
	})
	if err != nil {
		return Page[map[string]any]{}, err
	}
	return page(all, limit, cursor)
}

// Schedule reads one.
func (s *Service) Schedule(ctx context.Context, id int64) (map[string]any, error) {
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		r, err := catalog.GetSchedule(ctx, c, id)
		if errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		}
		out = scheduleJSON(r)
		return err
	})
	return out, err
}

// CreateSchedule adds a schedule; its first time is counted from now.
func (s *Service) CreateSchedule(ctx context.Context, req ScheduleRequest, actor string) (map[string]any, error) {
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		row, err := s.buildSchedule(ctx, c, req, time.Now().UTC())
		if err != nil {
			return err
		}
		r, err := catalog.CreateSchedule(ctx, c, row, actor)
		if err != nil {
			return scheduleErr(err)
		}
		out = scheduleJSON(r)
		return nil
	})
	return out, err
}

// UpdateSchedule replaces a schedule (the whole of what an administrator edits). The next time is counted again from now, so that an edit never makes a run that
// the old expression had due.
func (s *Service) UpdateSchedule(ctx context.Context, id int64, req ScheduleRequest, actor string) (map[string]any, error) {
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		if _, err := catalog.GetSchedule(ctx, c, id); errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		row, err := s.buildSchedule(ctx, c, req, time.Now().UTC())
		if err != nil {
			return err
		}
		row.ID = id
		r, err := catalog.UpdateSchedule(ctx, c, row, actor)
		if err != nil {
			return scheduleErr(err)
		}
		out = scheduleJSON(r)
		return nil
	})
	return out, err
}

// DeleteSchedule removes a schedule. A task that it started goes on.
func (s *Service) DeleteSchedule(ctx context.Context, id int64) error {
	return s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		if err := catalog.DeleteSchedule(ctx, c, id); errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		} else {
			return err
		}
	})
}

// ScheduleStarter is what the tick starts tasks through: the same checks as the operations of the same names (a repository that is not ready, a paused feature).
type ScheduleStarter struct{ S *Service }

// StartRun starts a scheduled backup run into the repository.
func (a ScheduleStarter) StartRun(ctx context.Context, kind string, repositoryID, scheduleID int64, fallbackToFull bool, actor string) (task.Task, error) {
	t, err := a.S.StartRun(ctx, RunRequest{Kind: kind, RepositoryID: &repositoryID, FallbackToFull: fallbackToFull, Trigger: "schedule", ScheduleID: scheduleID}, actor)
	if kind == string(engine.Incremental) && errors.Is(err, ErrCredentialsMissing) {
		return t, &schedule.Skip{Reason: "skipped: the repository is encrypted to a public key and an incremental backup cannot read the backup before it in this release"}
	}
	var aw *ArchiveWaitingError
	if errors.As(err, &aw) {
		// the time is skipped and the reason is recorded on the schedule, instead of a run that cannot end (issue 114)
		return t, &schedule.Skip{Reason: "skipped: " + aw.Error()}
	}
	return t, err
}

// StartExpire starts a scheduled expiry.
func (a ScheduleStarter) StartExpire(ctx context.Context, repositoryID int64, actor string) (task.Task, error) {
	_, t, err := a.S.ExpireBackups(ctx, repositoryID, false, actor)
	if errors.Is(err, ErrCredentialsMissing) {
		// a repository that is encrypted to a public key cannot be expired by a task: the schedule skips it and says why, instead of failing at every time
		return t, &schedule.Skip{Reason: "skipped: the repository is encrypted to a public key and its backups cannot be read by a task in this release"}
	}
	return t, err
}

// StartRestorePoint starts a scheduled restore point.
func (a ScheduleStarter) StartRestorePoint(ctx context.Context, scheduleID int64, actor string) (task.Task, error) {
	return a.S.StartRestorePoint(ctx, PointRequest{}, "schedule", scheduleID, actor)
}
