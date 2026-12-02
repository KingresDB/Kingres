// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The operations that end a restore (resume, roll back, clean up, take over) are for the restore of an instance and of a cluster. For a cluster the rollback is about every
// group of the plan and is refused when any one of them was promoted; the cleanup is for a finished restore; a restore of a table or a database has nothing to end.
func TestTheOperationsThatEndARestoreAreForAnInstanceAndForACluster(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	rec := &endTasks{state: task.Paused}
	s.Tasks, s.Topology = rec, topo{0: "a", 2: "b"}
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.CreateRepository(ctx, sys, "main", "directory", []byte(`{"path":"/x"}`), []byte(`{"mode":"none"}`), "id-1", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := sys.Exec(ctx, `UPDATE kingres_cp.backup_repository SET state = 'ready', cluster_default = true`); err != nil {
		t.Fatal(err)
	}
	groups := []restoreplan.GroupPlan{{GroupID: 0, SystemIdentifier: "s0", Backups: []string{"b0"}}, {GroupID: 2, SystemIdentifier: "s2", Backups: []string{"b2"}}}
	mk := func(kind string) int64 {
		plan := restoreplan.Plan{Kind: kind, Groups: groups, Request: restoreplan.Request{Kind: kind}}
		r, err := catalog.CreateRestore(ctx, sys, kind, plan.Request, plan, "d", "alice")
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	state := func(id int64, st string) {
		if _, err := sys.Exec(ctx, `UPDATE kingres_cp.backup_restore SET state = $2 WHERE id = $1`, id, st); err != nil {
			t.Fatal(err)
		}
	}
	cluster, table := mk("cluster"), mk("table")
	state(cluster, "running")
	state(table, "running")

	// a table has nothing to end
	for name, err := range map[string]error{
		"resume":   s.ResumeRestore(ctx, table, "t"),
		"takeover": s.TakeOverRestore(ctx, table, "takeover", "t"),
	} {
		if !errors.Is(err, service.ErrUnsupported) {
			t.Errorf("%s of a table: %v", name, err)
		}
	}
	if _, err := s.RollbackRestore(ctx, table, "rollback", "t"); !errors.Is(err, service.ErrUnsupported) {
		t.Errorf("rollback of a table: %v", err)
	}
	// a cluster restore without a task that is paused cannot be resumed
	if err := s.ResumeRestore(ctx, cluster, "t"); !errors.Is(err, service.ErrNotPaused) {
		t.Errorf("resume without a task: %v", err)
	}
	// the word
	var ve *service.ValidationError
	if _, err := s.RollbackRestore(ctx, cluster, "yes", "t"); !errors.As(err, &ve) {
		t.Errorf("the word: %v", err)
	}

	if err := catalog.SetRestoreTask(ctx, sys, cluster, 5); err != nil {
		t.Fatal(err)
	}
	// the rollback names every group, and is for the cluster
	tk, err := s.RollbackRestore(ctx, cluster, "rollback", "alice")
	if err != nil || tk.Kind != jobs.KindRestoreRollback || len(rec.got) != 1 {
		t.Fatalf("%+v %v", tk, err)
	}
	in := rec.got[0].input.(jobs.RestoreEndInput)
	if !in.Cluster || in.RestoreID != cluster || len(in.Plan.Groups) != 2 || rec.got[0].subjID != jobs.SubjectRestoreID {
		t.Fatalf("%+v %+v", in, rec.got[0])
	}

	// one promoted group is enough to refuse it
	j := restorestate.Journal{RestoreID: cluster, Kind: "cluster"}
	j.MarkPromoted(2)
	if err := restorestate.WriteJournal(dataDir, &j, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RollbackRestore(ctx, cluster, "rollback", "alice"); !errors.Is(err, service.ErrRestorePromoted) || len(rec.got) != 1 {
		t.Fatalf("a rollback after a promotion: %v", err)
	}

	// the cleanup is for a finished restore
	if _, err := s.CleanupRestore(ctx, cluster, "cleanup", "alice"); !errors.Is(err, service.ErrRestoreInProgress) {
		t.Fatalf("the cleanup of a restore that is not finished: %v", err)
	}
	state(cluster, "completed")
	if tk, err := s.CleanupRestore(ctx, cluster, "cleanup", "alice"); err != nil || tk.Kind != jobs.KindRestoreCleanup {
		t.Fatalf("%+v %v", tk, err)
	}
	if in := rec.got[1].input.(jobs.RestoreEndInput); !in.Cluster || len(in.Plan.Groups) != 2 {
		t.Fatalf("%+v", in)
	}
}

// endTasks is a starter that knows the state of the task of the restore.
type endTasks struct {
	recorder
	state     task.State
	cancelErr *task.Error
	cancelled []int64
	resumed   []int64
}

func (e *endTasks) TaskOf(_ context.Context, id int64) (task.Task, error) {
	return task.Task{ID: id, Kind: jobs.KindRestoreInstance, State: e.state, Error: e.cancelErr}, nil
}

func (e *endTasks) CancelPaused(_ context.Context, id int64) error {
	if e.state != task.Paused {
		return errors.New("the task is not paused")
	}
	e.cancelled = append(e.cancelled, id)
	e.state, e.cancelErr = task.Failed, &task.Error{Code: task.CodeCanceled}
	return nil
}

func (e *endTasks) Resume(_ context.Context, id int64) error {
	e.resumed = append(e.resumed, id)
	return nil
}

// H2 of the review: the row of the catalogue says "running" while the executor works too, so a rollback, a resume and a takeover look at the state of the task. A running
// task is never rolled back under its feet; a paused one is ended first, so that nothing resumes it afterwards; one that an earlier rollback ended is rolled back again.
func TestARollbackResumeAndTakeoverActOnlyOnAPausedTask(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	rec := &endTasks{state: task.Running}
	s.Tasks, s.Topology, s.ServerID = rec, topo{0: "a"}, "a"
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.CreateRepository(ctx, sys, "main", "directory", []byte(`{"path":"/x"}`), []byte(`{"mode":"none"}`), "id-1", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := sys.Exec(ctx, `UPDATE kingres_cp.backup_repository SET state = 'ready', cluster_default = true`); err != nil {
		t.Fatal(err)
	}
	g := 0
	plan := restoreplan.Plan{Kind: "instance", Groups: []restoreplan.GroupPlan{{GroupID: 0, SystemIdentifier: "s0", Backups: []string{"b0"}}}, Request: restoreplan.Request{Kind: "instance", GroupID: &g}}
	r, err := catalog.CreateRestore(ctx, sys, "instance", plan.Request, plan, "d", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sys.Exec(ctx, `UPDATE kingres_cp.backup_restore SET state = 'running' WHERE id = $1`, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SetRestoreTask(ctx, sys, r.ID, 9); err != nil {
		t.Fatal(err)
	}
	j := restorestate.Journal{RestoreID: r.ID, Kind: "instance"}
	if err := restorestate.WriteJournal(dataDir, &j, time.Now()); err != nil {
		t.Fatal(err)
	}
	// the task works: nothing is rolled back, resumed or taken over
	if _, err := s.RollbackRestore(ctx, r.ID, "rollback", "alice"); !errors.Is(err, service.ErrNotPaused) || len(rec.got) != 0 || len(rec.cancelled) != 0 {
		t.Fatalf("a rollback of a running task: %v %d %d", err, len(rec.got), len(rec.cancelled))
	}
	if err := s.ResumeRestore(ctx, r.ID, "alice"); !errors.Is(err, service.ErrNotPaused) || len(rec.resumed) != 0 {
		t.Fatalf("a resume of a running task: %v", err)
	}
	if err := s.TakeOverRestore(ctx, r.ID, "takeover", "alice"); !errors.Is(err, service.ErrNotPaused) || len(rec.resumed) != 0 {
		t.Fatalf("a takeover of a running task: %v", err)
	}
	// paused: the rollback ends the task first and starts under the subject of the restore
	rec.state = task.Paused
	tk, err := s.RollbackRestore(ctx, r.ID, "rollback", "alice")
	if err != nil || tk.Kind != jobs.KindRestoreRollback || len(rec.cancelled) != 1 || rec.cancelled[0] != 9 || rec.got[0].subjID != jobs.SubjectRestoreID || rec.got[0].subjType != jobs.SubjectRestoreType {
		t.Fatalf("%+v %v %v %+v", tk, err, rec.cancelled, rec.got)
	}
	// a rollback that did not finish is started again on the task that it cancelled, and cancels nothing more
	if _, err := s.RollbackRestore(ctx, r.ID, "rollback", "alice"); err != nil || len(rec.cancelled) != 1 || len(rec.got) != 2 {
		t.Fatalf("the second rollback: %v", err)
	}
	// a task that finished some other way is not rolled back
	rec.state, rec.cancelErr = task.Done, nil
	if _, err := s.RollbackRestore(ctx, r.ID, "rollback", "alice"); !errors.Is(err, service.ErrNotPaused) || len(rec.got) != 2 {
		t.Fatalf("a rollback of a finished task: %v", err)
	}
}
