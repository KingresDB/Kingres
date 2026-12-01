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
)

// The operations that end a restore (resume, roll back, clean up, take over) are for the restore of an instance and of a cluster. For a cluster the rollback is about every
// group of the plan and is refused when any one of them was promoted; the cleanup is for a finished restore; a restore of a table or a database has nothing to end.
func TestTheOperationsThatEndARestoreAreForAnInstanceAndForACluster(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	rec := &recorder{}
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

	// the rollback names every group, and is for the cluster
	tk, err := s.RollbackRestore(ctx, cluster, "rollback", "alice")
	if err != nil || tk.Kind != jobs.KindRestoreRollback || len(rec.got) != 1 {
		t.Fatalf("%+v %v", tk, err)
	}
	in := rec.got[0].input.(jobs.RestoreEndInput)
	if !in.Cluster || in.RestoreID != cluster || len(in.Plan.Groups) != 2 || rec.got[0].subjID != jobs.SubjectRestoreID+"-end" {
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
