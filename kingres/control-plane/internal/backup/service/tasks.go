// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The operations that start a task (contract 0.49.0): probeBackupRepository, expireBackups and startBackupRun, and the start of a verification, which the contract does
// not offer yet (it is asked for by the schedules and the console of a later step).

var (
	// ErrUnreachable is 409 repository_unreachable: the repository is not ready, so a backup into it would fail.
	ErrUnreachable = errors.New("the repository is not ready")
	// ErrPaused is 409 operation_in_progress: backups are paused (a restore is under way).
	ErrPaused = errors.New("backups are paused")
)

// TaskStarter starts a task and runs it (jobs.Starter).
type TaskStarter interface {
	Start(ctx context.Context, kind, subjType, subjID string, input any, actor string) (task.Task, error)
}

func (s *Service) needTasks() error {
	if s.Tasks == nil || s.Topology == nil {
		return fmt.Errorf("%w: this server cannot start tasks", ErrUnsupported)
	}
	return nil
}

// repositoryOf reads a repository of an enabled feature.
func (s *Service) repositoryOf(ctx context.Context, c *pgx.Conn, id int64) (catalog.Repository, jobs.RepoSpec, error) {
	if err := s.enabled(ctx, c); err != nil {
		return catalog.Repository{}, jobs.RepoSpec{}, err
	}
	r, err := catalog.GetRepository(ctx, c, id)
	if errors.Is(err, catalog.ErrNotFound) {
		return r, jobs.RepoSpec{}, ErrNotFound
	}
	if err != nil {
		return r, jobs.RepoSpec{}, err
	}
	spec, err := jobs.SpecOf(r, s.ClusterID())
	return r, spec, err
}

// StartProbe starts the task backup.repository.probe for a repository.
func (s *Service) StartProbe(ctx context.Context, id int64, actor string) (task.Task, error) {
	if err := s.needTasks(); err != nil {
		return task.Task{}, err
	}
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		_, _, err := s.repositoryOf(ctx, c, id)
		return err
	})
	if err != nil {
		return task.Task{}, err
	}
	return s.Tasks.Start(ctx, jobs.KindProbe, jobs.SubjectProbe, fmt.Sprint(id), jobs.ProbeInput{RepositoryID: id}, actor)
}

// ExpireBackups applies the retention policy of a repository. With dryRun it changes nothing and returns the plan; otherwise it starts the task backup.expire and
// returns it.
func (s *Service) ExpireBackups(ctx context.Context, id int64, dryRun bool, actor string) (*jobs.ExpirePlan, task.Task, error) {
	if dryRun {
		var plan jobs.ExpirePlan
		err := s.Sys(ctx, func(c *pgx.Conn) error {
			row, spec, err := s.repositoryOf(ctx, c, id)
			if err != nil {
				return err
			}
			if err := publicKeyRefusal(row, "the expiry of backups"); err != nil {
				return err
			}
			plan, err = jobs.ExpireRepository(ctx, c, s.Engine, spec, spec.Repository(filepath.Clean(s.DataDir), []string{filepath.Join(s.DataDir, "instances")}), time.Now().UTC(), true)
			return err
		})
		if err != nil {
			return nil, task.Task{}, err
		}
		return &plan, task.Task{}, nil
	}
	if err := s.needTasks(); err != nil {
		return nil, task.Task{}, err
	}
	var paused bool
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		row, _, err := s.repositoryOf(ctx, c, id)
		if err != nil {
			return err
		}
		if err := publicKeyRefusal(row, "the expiry of backups"); err != nil {
			return err
		}
		paused, err = catalog.Paused(ctx, c)
		return err
	})
	if err != nil {
		return nil, task.Task{}, err
	}
	if paused {
		return nil, task.Task{}, ErrPaused
	}
	t, err := s.Tasks.Start(ctx, jobs.KindExpire, jobs.SubjectExpire, fmt.Sprint(id), jobs.ExpireInput{RepositoryID: id}, actor)
	return nil, t, err
}

// RunRequest is the body of startBackupRun.
type RunRequest struct {
	Kind           string `json:"kind"`
	RepositoryID   *int64 `json:"repositoryId"`
	Groups         []int  `json:"groups"`
	FallbackToFull bool   `json:"fallbackToFull"`
	// Trigger and ScheduleID are set by the scheduler, never read from a request body.
	Trigger    string `json:"-"`
	ScheduleID int64  `json:"-"`
}

// StartRun starts the task backup.run: a full or incremental backup of every group (or the groups named), one after the other.
func (s *Service) StartRun(ctx context.Context, req RunRequest, actor string) (task.Task, error) {
	if req.Kind != string(engine.Full) && req.Kind != string(engine.Incremental) {
		return task.Task{}, &ValidationError{"kind", "the kind of a backup run is full or incremental"}
	}
	if err := s.needTasks(); err != nil {
		return task.Task{}, err
	}
	primaries, err := s.Topology.Primaries(ctx)
	if err != nil {
		return task.Task{}, fmt.Errorf("reading where the primaries run: %w", err)
	}
	var all []int
	for g := range primaries {
		all = append(all, g)
	}
	sort.Ints(all)
	groups := all
	if len(req.Groups) > 0 {
		groups = nil
		seen := map[int]bool{}
		for _, g := range req.Groups {
			if _, ok := primaries[g]; !ok {
				return task.Task{}, &ValidationError{"groups", fmt.Sprintf("group %d has no active primary", g)}
			}
			if !seen[g] {
				seen[g] = true
				groups = append(groups, g)
			}
		}
		sort.Ints(groups)
	}
	if len(groups) == 0 {
		return task.Task{}, &ValidationError{"groups", "the cluster has no group with an active primary"}
	}
	var controlOn bool
	var parallel int
	var repoID int64
	err = s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		chosen, err := s.pickRepository(ctx, c, req.RepositoryID)
		if err != nil {
			return err
		}
		repoID = chosen.ID
		if req.Kind == string(engine.Incremental) {
			// an incremental backup reads the manifest of the backup before it, which no server can read for a repository that is encrypted to a public key
			if err := publicKeyRefusal(*chosen, "an incremental backup"); err != nil {
				return err
			}
		}
		paused, err := catalog.Paused(ctx, c)
		if err != nil {
			return err
		}
		if paused {
			return ErrPaused
		}
		if err := archiveWaiting(ctx, c); err != nil {
			return err
		}
		st, err := catalog.LoadSettings(ctx, c)
		if err != nil {
			return err
		}
		if chosen.IsFull(st.Repository.FullPercentFree) {
			pct, _ := chosen.FreePercent()
			return fmt.Errorf("%w: %q has %.1f percent free and repository.fullPercentFree is %d: free room or retire backups, then try again", ErrRepositoryFull, chosen.Name, pct, st.Repository.FullPercentFree)
		}
		controlOn = st.Backup.ControlFilesEnabled
		parallel = st.Backup.MaxParallelGroups
		return nil
	})
	if err != nil {
		return task.Task{}, err
	}
	trigger := req.Trigger
	if trigger == "" {
		trigger = "manual"
	}
	in := jobs.RunInput{RepositoryID: repoID, Kind: req.Kind, Groups: groups, FallbackToFull: req.FallbackToFull, Trigger: trigger, ScheduleID: req.ScheduleID, Parallel: parallel}
	if controlOn {
		servers, err := s.Topology.Servers(ctx)
		if err != nil {
			return task.Task{}, fmt.Errorf("reading the servers of the cluster: %w", err)
		}
		sort.Strings(servers)
		in.ControlServers = servers
	}
	return s.Tasks.Start(ctx, jobs.KindRun, jobs.SubjectRun, jobs.RunSubjectID, in, actor)
}

// StartVerify starts the task backup.verify for one backup, at level 1 (the repository), 2 (a restore to a scratch place) or 3 (and pg_verifybackup).
func (s *Service) StartVerify(ctx context.Context, backupID int64, level int, actor string) (task.Task, error) {
	if level < int(engine.VerifyRepository) || level > int(engine.VerifyCombined) {
		return task.Task{}, &ValidationError{"level", "the level of a verification is 1, 2 or 3"}
	}
	if err := s.needTasks(); err != nil {
		return task.Task{}, err
	}
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		b, err := catalog.GetBackup(ctx, c, backupID)
		if errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if b.State == "running" || b.State == "failed" || b.State == "expired" {
			return &ValidationError{"backupId", "a backup that is " + b.State + " cannot be verified"}
		}
		lins, err := catalog.ListLineages(ctx, c)
		if err != nil {
			return err
		}
		for _, l := range lins {
			if l.ID != b.LineageID {
				continue
			}
			row, err := catalog.GetRepository(ctx, c, l.RepositoryID)
			if err != nil {
				return err
			}
			return publicKeyRefusal(row, "the verification of a backup")
		}
		return nil
	})
	if err != nil {
		return task.Task{}, err
	}
	return s.Tasks.Start(ctx, jobs.KindVerify, jobs.SubjectVerify, fmt.Sprint(backupID), jobs.VerifyInput{BackupID: backupID, Level: level}, actor)
}
