// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The four operations that continue or end a restore (contract 0.49.0): resumeRestore, rollbackRestore, takeOverRestore and cleanupRestore.

// RestoreResumer resumes a paused task and runs it on this server (jobs.Starter).
type RestoreResumer interface {
	Resume(ctx context.Context, id int64) error
}

// RestoreTasks lets the operations that end a restore see the task of a restore and end a paused one (jobs.Starter). A rollback, a resume and a takeover act only on a task
// that is paused: the state of the row of the catalogue says nothing of that ("running", or "planned" for an instance, while the executor works too).
type RestoreTasks interface {
	TaskOf(ctx context.Context, id int64) (task.Task, error)
	CancelPaused(ctx context.Context, id int64) error
}

// restoreTaskOf reads the task of a restore. It is ErrNotPaused when the restore has no task.
func (s *Service) restoreTaskOf(ctx context.Context, row catalog.Restore) (task.Task, error) {
	if row.TaskID == nil {
		return task.Task{}, ErrNotPaused
	}
	rt, ok := s.Tasks.(RestoreTasks)
	if !ok {
		return task.Task{}, fmt.Errorf("%w: this server cannot read the task of a restore", ErrUnsupported)
	}
	t, err := rt.TaskOf(ctx, *row.TaskID)
	if err != nil {
		return task.Task{}, fmt.Errorf("%w: %v", ErrNotPaused, err)
	}
	return t, nil
}

// needPaused says that the task of the restore is paused (a resume and a takeover).
func (s *Service) needPaused(ctx context.Context, row catalog.Restore) error {
	t, err := s.restoreTaskOf(ctx, row)
	if err != nil {
		return err
	}
	if t.State != task.Paused {
		return fmt.Errorf("%w: the task of the restore is %s", ErrNotPaused, t.State)
	}
	return nil
}

func timeNow() time.Time { return time.Now().UTC() }

// ErrNotPaused is 409 restore_in_progress for a resume or a takeover of a restore that is not paused.
var ErrNotPaused = errors.New("the restore is not paused")

// ErrRestorePromoted is 409 restore_promoted: the restored instance was promoted, and the old data is an alternate history.
var ErrRestorePromoted = errors.New("the restored instance was promoted")

// ErrNewerJournal is 409 restore_in_progress for a takeover when another server holds a newer journal: that server is the executor, or was the last one to act.
var ErrNewerJournal = errors.New("another server holds a newer journal of this restore")

func (s *Service) restoreRow(ctx context.Context, id int64) (catalog.Restore, restoreplan.Plan, error) {
	var row catalog.Restore
	var plan restoreplan.Plan
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		var err error
		row, err = catalog.GetRestore(ctx, c, id)
		if errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		}
		return err
	})
	if err != nil {
		return row, plan, err
	}
	if len(row.Plan) > 0 {
		if err := json.Unmarshal(row.Plan, &plan); err != nil {
			return row, plan, fmt.Errorf("the plan of restore %d cannot be read: %w", id, err)
		}
	}
	return row, plan, nil
}

// needEndable says that the restore is one that these operations are about: the restore of an instance or of a cluster (a table and a database restore end by themselves and
// leave nothing to resume, roll back or clean up).
func (s *Service) needEndable(row catalog.Restore) error {
	if row.Kind != restoreplan.KindInstance && row.Kind != restoreplan.KindCluster {
		return fmt.Errorf("%w: this operation is available for the restore of an instance or of a cluster", ErrUnsupported)
	}
	return nil
}

// ResumeRestore resumes the paused task of a restore.
func (s *Service) ResumeRestore(ctx context.Context, id int64, actor string) error {
	row, _, err := s.restoreRow(ctx, id)
	if err != nil {
		return err
	}
	if err := s.needEndable(row); err != nil {
		return err
	}
	if err := s.needPaused(ctx, row); err != nil {
		return err
	}
	r, ok := s.Tasks.(RestoreResumer)
	if !ok {
		return fmt.Errorf("%w: this server cannot resume a task", ErrUnsupported)
	}
	if err := r.Resume(ctx, *row.TaskID); err != nil {
		return fmt.Errorf("%w: %v", ErrNotPaused, err)
	}
	return nil
}

func (s *Service) endInput(ctx context.Context, row catalog.Restore, plan restoreplan.Plan, actor string) (jobs.RestoreEndInput, error) {
	cluster := row.Kind == restoreplan.KindCluster
	if !cluster && plan.Request.GroupID == nil {
		return jobs.RestoreEndInput{}, errors.New("the plan of the restore names no group")
	}
	var rep *catalog.Repository
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		rep, err = s.pickRepository(ctx, c, plan.Request.RepositoryID)
		return err
	})
	if err != nil {
		return jobs.RestoreEndInput{}, err
	}
	in := jobs.RestoreEndInput{RestoreID: row.ID, RepositoryID: rep.ID, Plan: plan, Role: actor, Cluster: cluster}
	if plan.Request.GroupID != nil {
		in.GroupID = *plan.Request.GroupID
	}
	if row.TaskID != nil {
		in.RestoreTaskID = *row.TaskID
	}
	return in, nil
}

func wordIs(got, want string) error {
	if got != want {
		return &ValidationError{"confirm", "type the word " + want + " to confirm"}
	}
	return nil
}

// RollbackRestore starts the rollback of a restore that is paused and whose restored instance was not promoted.
func (s *Service) RollbackRestore(ctx context.Context, id int64, confirm, actor string) (task.Task, error) {
	if err := wordIs(confirm, "rollback"); err != nil {
		return task.Task{}, err
	}
	if err := s.needTasks(); err != nil {
		return task.Task{}, err
	}
	row, plan, err := s.restoreRow(ctx, id)
	if err != nil {
		return task.Task{}, err
	}
	if err := s.needEndable(row); err != nil {
		return task.Task{}, err
	}
	// The row of an instance restore stays "planned" while its task works and while it is paused: only the task says which.
	if row.State != "running" && row.State != "planned" {
		return task.Task{}, fmt.Errorf("%w: the restore is %s", ErrNotPaused, row.State)
	}
	// The restore is paused: a task that works (the row says running then too) is not rolled back under its feet. A task that an earlier rollback cancelled may be rolled back again.
	rt, err := s.restoreTaskOf(ctx, row)
	if err != nil {
		return task.Task{}, err
	}
	cancelled := rt.State == task.Failed && rt.Error != nil && rt.Error.Code == task.CodeCanceled
	if rt.State != task.Paused && !cancelled {
		return task.Task{}, fmt.Errorf("%w: the task of the restore is %s", ErrNotPaused, rt.State)
	}
	in, err := s.endInput(ctx, row, plan, actor)
	if err != nil {
		return task.Task{}, err
	}
	if j, ok, _ := restorestate.ReadJournal(s.DataDir); ok && j.RestoreID == id {
		for _, g := range in.Plan.Groups {
			if j.IsPromoted(g.GroupID) {
				return task.Task{}, ErrRestorePromoted
			}
		}
	}
	if rt.State == task.Paused {
		// The paused task is ended first, and only while it is paused: nothing can resume it between the check and the rollback, and the subject is free for the rollback.
		if err := s.Tasks.(RestoreTasks).CancelPaused(ctx, rt.ID); err != nil {
			return task.Task{}, fmt.Errorf("%w: %v", ErrNotPaused, err)
		}
	}
	return s.Tasks.Start(ctx, jobs.KindRestoreRollback, jobs.SubjectRestoreType, jobs.SubjectRestoreID, in, actor)
}

// CleanupRestore starts the removal of the old data directories of a restore that finished.
func (s *Service) CleanupRestore(ctx context.Context, id int64, confirm, actor string) (task.Task, error) {
	if err := wordIs(confirm, "cleanup"); err != nil {
		return task.Task{}, err
	}
	if err := s.needTasks(); err != nil {
		return task.Task{}, err
	}
	row, plan, err := s.restoreRow(ctx, id)
	if err != nil {
		return task.Task{}, err
	}
	if err := s.needEndable(row); err != nil {
		return task.Task{}, err
	}
	if row.State != "completed" {
		return task.Task{}, fmt.Errorf("%w: the restore is %s: only a finished restore is cleaned up", ErrRestoreInProgress, row.State)
	}
	in, err := s.endInput(ctx, row, plan, actor)
	if err != nil {
		return task.Task{}, err
	}
	return s.Tasks.Start(ctx, jobs.KindRestoreCleanup, jobs.SubjectRestoreType, jobs.SubjectRestoreID, in, actor)
}

// TakeOverRestore makes this server the executor of a paused restore whose executor is lost: the journal that this server holds must be the newest that any server that
// answers holds.
func (s *Service) TakeOverRestore(ctx context.Context, id int64, confirm, actor string) error {
	if err := wordIs(confirm, "takeover"); err != nil {
		return err
	}
	row, _, err := s.restoreRow(ctx, id)
	if err != nil {
		return err
	}
	if err := s.needEndable(row); err != nil {
		return err
	}
	if err := s.needPaused(ctx, row); err != nil {
		return err
	}
	j, ok, err := restorestate.ReadJournal(s.DataDir)
	if err != nil {
		return err
	}
	if !ok || j.RestoreID != id {
		return fmt.Errorf("%w: this server holds no journal of restore %d", ErrNotFound, id)
	}
	if s.RestorePeers != nil && s.Topology != nil {
		servers, err := s.Topology.Servers(ctx)
		if err != nil {
			return err
		}
		if s.LeaderTerm != nil {
			if term, leads := s.LeaderTerm(); leads {
				ctx = fence.With(ctx, jobs.EndFence(j, term))
			}
		}
		for _, srv := range servers {
			if srv == s.ServerID {
				continue
			}
			rep, err := s.RestorePeers.Fence(ctx, srv, jobs.RestoreFenceRequest{Op: jobs.FenceGet, RestoreID: id})
			if err != nil || rep.Journal == nil {
				continue // a server that does not answer has nothing to say
			}
			if rep.Journal.RestoreID == id && rep.Journal.Seq > j.Seq {
				return fmt.Errorf("%w: server %s holds sequence %d, this one %d", ErrNewerJournal, srv, rep.Journal.Seq, j.Seq)
			}
		}
	}
	j.Executor = s.ServerID
	if err := restorestate.WriteJournal(s.DataDir, &j, timeNow()); err != nil {
		return err
	}
	r, ok := s.Tasks.(RestoreResumer)
	if !ok || row.TaskID == nil {
		return fmt.Errorf("%w: this server cannot resume the task", ErrUnsupported)
	}
	if err := r.Resume(ctx, *row.TaskID); err != nil {
		return fmt.Errorf("%w: %v", ErrNotPaused, err)
	}
	return nil
}
