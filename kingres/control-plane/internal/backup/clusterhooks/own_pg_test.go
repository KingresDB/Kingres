// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterhooks

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The restored system database was written before the task of the restore existed. The reconciliation writes the row of that task into it, with the lease the run holds, so that
// the renewals and the records of the steps of the run go on, and the task is claimed by the next leader when the run ends with its process. The tasks of the past are ended,
// but not this one; a second reconciliation (after the managers were restarted) changes nothing about it; and the numbers of the tasks go on above its id.
func TestTheOwnTaskOfTheRestoreIsWrittenIntoTheRestoredSystemDatabase(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	// what the point had: a rebalance that was running (the exclusion of a restore refuses a row beside it) and an old task that is done
	exec(t, sys, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by) VALUES ('rebalance', 'running', 'cluster', 'rebalance', 'alice'), ('ledger.verify', 'done', 'server', 'a', 'alice')`)
	steps := []task.StepState{{Name: "one", State: task.StepDone}, {Name: "two", State: task.StepRunning}, {Name: "three", State: task.StepPending}}
	created := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	own := &OwnTask{
		Task:     task.Task{ID: 9001, Kind: "backup.restore.cluster", SubjectType: "cluster", SubjectID: "backup-restore", Input: json.RawMessage(`{"restoreId":41}`), CreatedAt: created, CreatedBy: "alice", Steps: steps, Percent: 33},
		Lease:    task.Lease{Holder: "server-a/1", Epoch: 7},
		LeaseFor: time.Minute,
	}
	rc := ReconcileInput{RestoreID: 41, Kind: "cluster", Target: json.RawMessage(`{}`), Plan: json.RawMessage(`{}`), Digest: "d", Actor: "alice", Own: own}
	res, err := Reconcile(ctx, sys, rc)
	if err != nil || res.TasksEnded != 1 || !res.OwnRecorded {
		t.Fatalf("%+v %v", res, err)
	}
	store := task.NewPGStore(sys)
	got, err := store.Get(ctx, 9001)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != task.Running || got.Kind != "backup.restore.cluster" || got.SubjectID != "backup-restore" || got.CreatedBy != "alice" || !got.CreatedAt.Equal(created) ||
		got.Holder != "server-a/1" || got.Epoch != 7 || len(got.Steps) != 3 || got.Steps[1].State != task.StepRunning || string(got.Input) != `{"restoreId": 41}` {
		t.Fatalf("the row: %+v", got)
	}
	if time.Until(got.LeaseExpires) < 30*time.Second {
		t.Fatalf("the lease ends at %v", got.LeaseExpires)
	}
	// the run goes on with its lease: it renews, records its step and finishes the task; another holder is refused
	if err := store.Renew(ctx, 9001, own.Lease, time.Minute); err != nil {
		t.Fatalf("a renewal of the run: %v", err)
	}
	if err := store.Renew(ctx, 9001, task.Lease{Holder: "server-b/1", Epoch: 7}, time.Minute); err == nil {
		t.Fatal("another holder renewed the lease")
	}
	if _, err := store.SetStep(ctx, 9001, own.Lease, 1, task.StepDone, 66); err != nil {
		t.Fatalf("the record of a step: %v", err)
	}
	// the other tasks: the rebalance is ended, the done one is left
	var ended, active int
	if err := sys.QueryRow(ctx, `SELECT count(*) FILTER (WHERE error->>'code' = $1), count(*) FILTER (WHERE state = 'running') FROM kingres_cp.task`, Superseded).Scan(&ended, &active); err != nil || ended != 1 || active != 1 {
		t.Fatalf("%d ended, %d running: %v", ended, active, err)
	}
	// repeated after the managers restarted: this task is not ended, not written twice, and its record is not undone
	res, err = Reconcile(ctx, sys, rc)
	if err != nil || res.TasksEnded != 0 || res.OwnRecorded {
		t.Fatalf("%+v %v", res, err)
	}
	if again, _ := store.Get(ctx, 9001); again.State != task.Running || again.Steps[1].State != task.StepDone {
		t.Fatalf("the second reconciliation changed the row: %+v", again)
	}
	// a task made later takes a number above this one
	next, err := store.Create(ctx, task.Task{Kind: "ledger.verify", SubjectType: "server", SubjectID: "z", Input: json.RawMessage(`{}`), CreatedBy: "bob", CreatedAt: created})
	if err != nil || next.ID <= 9001 {
		t.Fatalf("a later task got id %d: %v", next.ID, err)
	}
	// without an own task nothing is written and nothing is spared
	exec(t, sys, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by) VALUES ('certificate.renew', 'pending', 'server', 'q', 'alice')`)
	rc.Own = nil
	if res, err = Reconcile(ctx, sys, rc); err != nil || res.TasksEnded != 3 || res.OwnRecorded {
		t.Fatalf("%+v %v", res, err)
	}
}
