// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// A restore of a cluster that failed and was rolled back with the local rollback is never continued: it ends as rolled back, with its task, once every server is rolled back;
// and the cluster can be restored again. Releases up to 0.5.6 "continued" it for ever on the directories that had been put back.
func TestARestoreThatWasRolledBackLocallyEndsAndIsNeverContinued(t *testing.T) {
	f := newRIFixture(t)
	ctx := context.Background()
	f.fill()
	tk, restoreID := f.startClusterAt(&clusterHooks{}, "nosuchpoint")
	if tk.State != task.Paused {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	srv := f.tasks.Peers.(*Dispatcher).Worker.Restore
	rep, err := restoreinst.LocalRollback(ctx, f.dataDir, srv.Restorer, f.in.Manager, srv.Locate, restoreinst.LocalRollbackRequest{RestoreID: restoreID,
		Confirm: restoreinst.LocalRollbackConfirmation(restoreID), Reason: "test", Actor: "test"}, time.Now())
	if err != nil {
		t.Fatalf("%+v %v", rep, err)
	}
	if n := f.count(); n != 2300 {
		t.Fatalf("%d rows after the local rollback", n)
	}
	// the row of the task as the old system database holds it: running, under a lease that lasts for hours
	var taskRow int64
	if err := f.sys.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, subject_type, subject_id, state, input, created_by, lease_holder, lease_epoch, lease_expires_at)
		VALUES ($1, 'restore', 'cluster', 'running', '{}', 'alice', 'a', 1, now() + interval '6 hours') RETURNING id`, KindRestoreCluster).Scan(&taskRow); err != nil {
		t.Fatal(err)
	}
	if _, err := f.sys.Exec(ctx, `UPDATE kingres_cp.backup_restore SET task_id = $1, state = 'planned' WHERE id = $2`, taskRow, restoreID); err != nil {
		t.Fatal(err)
	}
	data, _ := f.in.Manager.DataDir(1)
	control, err := os.Stat(data + "/PG_VERSION")
	if err != nil {
		t.Fatal(err)
	}
	// the server is still held (not rolled back yet, as the others of a cluster would be): the restore waits, names the server and continues nothing
	if err := restorestate.WriteMarker(f.dataDir, restorestate.Marker{RestoreID: restoreID, Scope: restorestate.ScopeCluster}); err != nil {
		t.Fatal(err)
	}
	ran, err := f.tasks.ContinueWindow(WithHeld(ctx))
	if ran || err == nil || !strings.Contains(err.Error(), "rollback-local") || !strings.Contains(err.Error(), " on a") {
		t.Fatalf("%v %v", ran, err)
	}
	if err := restorestate.RemoveMarker(f.dataDir, restoreID); err != nil {
		t.Fatal(err)
	}
	ran, err = f.tasks.ContinueWindow(WithHeld(ctx))
	if !ran || err != nil {
		t.Fatalf("the end: %v %v", ran, err)
	}
	var state, lease string
	var result json.RawMessage
	if err := f.sys.QueryRow(ctx, `SELECT state, coalesce(lease_holder, '') FROM kingres_cp.task WHERE id = $1`, taskRow).Scan(&state, &lease); err != nil || state != "failed" || lease != "" {
		t.Fatal(state, lease, err)
	}
	row, err := catalog.GetRestore(ctx, f.sys, restoreID)
	if result = row.Result; err != nil || row.State != "rolledBack" || !strings.Contains(string(result), "rollback-local") {
		t.Fatal(row.State, string(result), err)
	}
	if ran, err = f.tasks.ContinueWindow(WithHeld(ctx)); ran || err != nil {
		t.Fatal("a second run must change nothing:", ran, err)
	}
	if now, err := os.Stat(data + "/PG_VERSION"); err != nil || !os.SameFile(control, now) {
		t.Fatal("the data directory that the rollback put back was replaced")
	}
	if n := f.count(); n != 2300 {
		t.Fatalf("%d rows", n)
	}
	if files, _ := os.ReadDir(f.dataDir + "/backup/restores"); len(files) != 0 {
		t.Fatalf("state files of the restore stayed: %v", files)
	}
	// and a second restore of the cluster works
	if err := f.teng.Cancel(ctx, tk.ID); err != nil {
		t.Fatal(err)
	}
	tk2, _ := f.startCluster(&clusterHooks{})
	if tk2.State != task.Done {
		t.Fatalf("the second restore: %s %+v (%s)", tk2.State, tk2.Error, tk2.Detail)
	}
	if n := f.count(); n != 1500 {
		t.Fatalf("%d rows after the second restore", n)
	}
}
