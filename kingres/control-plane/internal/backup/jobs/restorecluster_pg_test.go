// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/clusterhooks"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/seqmargin"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// clusterHooks stands for the cluster around the restore: the hold of the clients, the sequences, the reconciliation of the system database, the first restore point.
type clusterHooks struct {
	recordingHooks
	mu      sync.Mutex
	owns    []*clusterhooks.OwnTask
	reads   int
	holdErr error
	raised  []seqmargin.Raise
	// atReconcile, when set, is called at every call of Reconcile (the test reads what the promotion left on the instance).
	atReconcile func()
}

func (h *clusterHooks) Hold(context.Context) error { h.note("hold"); return h.holdErr }
func (h *clusterHooks) Release(context.Context) error {
	h.note("release")
	return nil
}

var seqKey = seqmargin.Key{Group: 1, Database: "shop", Schema: "public", Name: "orders_id_seq"}

// Sequences answers three readings in turn: the first (before the clients are out), the final (after) and the restored one.
func (h *clusterHooks) Sequences(context.Context) (seqmargin.Reading, error) {
	h.mu.Lock()
	h.reads++
	n := h.reads
	h.mu.Unlock()
	h.note("sequences")
	return seqmargin.Reading{seqKey: seqmargin.Seq{Last: []int64{100, 250, 120}[(n-1)%3]}}, nil
}
func (h *clusterHooks) RaiseSequences(_ context.Context, r []seqmargin.Raise) error {
	h.note("raise")
	h.raised = r
	return nil
}
func (h *clusterHooks) StoreNetwork(_ context.Context, n *restorestate.NetworkSnapshot) error {
	if n != nil {
		h.note("storeNetwork")
	}
	return nil
}

func (h *clusterHooks) Reconcile(_ context.Context, id int64, own *clusterhooks.OwnTask) error {
	h.note("reconcile")
	if h.atReconcile != nil {
		h.atReconcile()
	}
	h.owns = append(h.owns, own)
	return nil
}
func (h *clusterHooks) FirstPoint(context.Context) (string, error) {
	h.note("first point")
	return "kingres-rp-after-restore", nil
}

func (f *riFixture) startCluster(hooks ClusterHooks) (task.Task, int64) {
	return f.startClusterAt(hooks, "rp1")
}

// startClusterAt starts the restore of the cluster to the restore point of that name (one that the backup does not have makes the replay fail after the point of no return).
func (f *riFixture) startClusterAt(hooks ClusterHooks, point string) (task.Task, int64) {
	f.t.Helper()
	ctx := context.Background()
	f.tasks.Hooks = hooks
	st, err := f.eng.ArchiveStatus(ctx, f.lin)
	if err != nil || st.LastArchived == "" {
		f.t.Fatalf("%+v %v", st, err)
	}
	plan := restoreplan.Plan{Kind: restoreplan.KindCluster, Digest: "d", Point: &point, Servers: []restoreplan.ServerPlan{{ServerID: "a", DiskNeededBytes: 1 << 20}},
		Groups: []restoreplan.GroupPlan{{GroupID: 1, SystemIdentifier: f.sysid, Backups: []string{f.label}, Target: restoreplan.GroupTarget{Kind: "name", Value: point, Timeline: 1}, RestoreLSN: f.pointLSN,
			LastArchivedSegment: st.LastArchived}}}
	pid := int64(1)
	plan.Request = restoreplan.Request{Kind: restoreplan.KindCluster, Target: restoreplan.Target{Type: restoreplan.TargetRestorePoint, RestorePointID: &pid}}
	row, err := catalog.CreateRestore(ctx, f.sys, "cluster", plan.Request, plan, "d", "alice")
	if err != nil {
		f.t.Fatal(err)
	}
	tk, err := f.starter.Start(ctx, KindRestoreCluster, SubjectRestoreType, SubjectRestoreID, RestoreClusterInput{RestoreID: row.ID, RepositoryID: f.repoID, Plan: plan, Role: "alice"}, "alice")
	if err != nil {
		f.t.Fatal(err)
	}
	f.starter.Wait()
	got, _ := f.teng.Get(ctx, tk.ID)
	return got, row.ID
}

func TestRestoreOfAClusterToARestorePointThroughTheTask(t *testing.T) {
	f := newRIFixture(t)
	ctx := context.Background()
	f.fill()
	h := &clusterHooks{}
	// the promotion is recorded in the restoring mark of the instance before the restored system database is written to: from then on the HA path may start it
	var promotedAtReconcile []bool
	h.atReconcile = func() { promotedAtReconcile = append(promotedAtReconcile, f.in.Manager.RestoringPromoted(1)) }
	tk, restoreID := f.startCluster(h)
	if tk.State != task.Done {
		t.Fatalf("the restore: %s %+v (%s)", tk.State, tk.Error, tk.Detail)
	}
	if len(promotedAtReconcile) == 0 || !promotedAtReconcile[0] {
		t.Fatalf("the instance was not marked as promoted when the system database was reconciled: %v", promotedAtReconcile)
	}
	if n := f.count(); n != 1500 {
		t.Fatalf("the restored group has %d rows, want the 1500 of the restore point (not the 2200 that were archived)", n)
	}
	// the order: the sequences are read, the clients are held, the sequences are read again, then the claim, the reconciliation, the resolution, the third reading and the raise,
	// the standbys, and at the end the clients are let in, the first point and the first backup
	if got := strings.Join(h.calls, ","); got != "sequences,hold,sequences,reconcile,claim ,reconcile,resolve,sequences,raise,standbys,release,first point" {
		t.Fatalf("the cluster hooks were called as %q", got)
	}
	// the restore's own task is handed to the reconciliation twice: when the map group is promoted (the restored system database is writable and has no row of it) and again
	// after the managers were restarted; the steps before the one that is running are done
	if len(h.owns) != 2 || h.owns[0] == nil || h.owns[1] == nil || h.owns[0].Task.ID != tk.ID || h.owns[0].Task.Kind != KindRestoreCluster || h.owns[0].Lease.Holder == "" || h.owns[0].LeaseFor <= 0 {
		t.Fatalf("the own task of the restore: %+v", h.owns)
	}
	for i, want := range []string{rcStepWindow, rcStepClaim} {
		running := ""
		for _, s := range h.owns[i].Task.Steps {
			if s.State == task.StepRunning {
				running = s.Name
			}
		}
		if running != want || h.owns[i].Task.DoneSteps() == 0 || h.owns[i].Task.State != task.Running {
			t.Fatalf("the steps handed over at the %d. call: %+v", i+1, h.owns[i].Task.Steps)
		}
	}
	if h.owns[0].Task.DoneSteps() >= h.owns[1].Task.DoneSteps() {
		t.Fatalf("done steps %d then %d", h.owns[0].Task.DoneSteps(), h.owns[1].Task.DoneSteps())
	}
	if len(h.raised) != 1 || h.raised[0].Restored != 120 || h.raised[0].To != 250+1500 {
		t.Fatalf("the sequence was raised as %+v: it must go above what was issued before the clients were put out (250) by ten times the use that was observed (150)", h.raised)
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker stayed")
	}
	if j, ok, _ := restorestate.ReadJournal(f.dataDir); !ok || j.Kind != "cluster" || !j.IsPromoted(1) {
		t.Fatalf("the journal: %+v", j)
	}
	row, _ := catalog.GetRestore(ctx, f.sys, restoreID)
	var rep clusterReport
	if row.State != "completed" || json.Unmarshal(row.Result, &rep) != nil || rep.RestorePoint != "rp1" || rep.FirstPoint != "kingres-rp-after-restore" || rep.FirstBackup != 0 || !rep.FirstBackupPending ||
		!strings.Contains(rep.Sequences, "1 raised") || len(rep.OldDirs) != 1 || rep.OldDirs[0].Bytes == 0 {
		t.Fatalf("%s %+v", row.State, rep)
	}
	f.wantFirstBackup(restoreID)
	data, _ := f.in.Manager.DataDir(1)
	if _, err := os.Stat(data + ".before-restore-" + itoa(restoreID)); err != nil {
		t.Fatalf("the old data directory was not kept: %v", err)
	}
}

// A hold that fails before the point of no return lets the clients in again and changes nothing else.
func TestAClusterRestoreThatCannotHoldTheClientsReleasesThemAndChangesNothing(t *testing.T) {
	f := newRIFixture(t)
	f.fill()
	h := &clusterHooks{holdErr: errors.New("a session would not end")}
	tk, restoreID := f.startCluster(h)
	if tk.State != task.Failed || tk.Mark == MarkCommitted {
		t.Fatalf("%s %+v mark %q", tk.State, tk.Error, tk.Mark)
	}
	// released by the step that failed and again by the hook of the failed task (a release twice is harmless)
	if got := strings.Join(h.calls, ","); !strings.HasPrefix(got, "sequences,hold,release") {
		t.Fatalf("the hooks were called as %q: the clients must be let in again", got)
	}
	if _, held := f.in.Manager.Restoring(1); held {
		t.Fatal("the instance was marked restoring")
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker stayed on a restore that failed before the point of no return")
	}
	data, _ := f.in.Manager.DataDir(1)
	if _, err := os.Stat(data + ".restore-" + itoa(restoreID)); err == nil {
		t.Fatal("a directory was restored")
	}
}

// A restore of a cluster that fails after the point of no return and before any group was promoted pauses; the rollback puts the old directory of every group back, starts the old
// instances, lets the clients in and ends the paused restore. After a promotion the rollback is refused (one group is enough), and the cleanup of a finished restore removes the
// old directory of every group.
func TestARestoreOfAClusterThatPausedCanBeRolledBack(t *testing.T) {
	f := newRIFixture(t)
	ctx := context.Background()
	f.fill()
	h := &clusterHooks{}
	tk, restoreID := f.startClusterAt(h, "nosuchpoint")
	if tk.State != task.Paused || tk.Mark != MarkCommitted {
		t.Fatalf("a failure after the stop must pause the task, got %s %+v mark %q", tk.State, tk.Error, tk.Mark)
	}
	if m, ok, _ := restorestate.ReadMarker(f.dataDir); !ok || m.RestoreID != restoreID || m.Scope != restorestate.ScopeCluster {
		t.Fatalf("the marker must hold while the restore is paused: %+v %v", m, ok)
	}
	plan := restoreplan.Plan{Kind: restoreplan.KindCluster, Groups: []restoreplan.GroupPlan{{GroupID: 1, SystemIdentifier: f.sysid, Backups: []string{f.label}}}}
	in := RestoreEndInput{RestoreID: restoreID, RepositoryID: f.repoID, Plan: plan, Cluster: true, RestoreTaskID: tk.ID, Role: "alice"}

	// one group that was promoted is enough to refuse the way back, and nothing changes
	j, _, _ := restorestate.ReadJournal(f.dataDir)
	j.MarkPromoted(1)
	if err := restorestate.WriteJournal(f.dataDir, &j, time.Now()); err != nil {
		t.Fatal(err)
	}
	if rb := f.end(KindRestoreRollback, in); rb.State != task.Failed || rb.Error == nil || rb.Error.Code != "restore_promoted" {
		t.Fatalf("a rollback after a promotion: %s %+v", rb.State, rb.Error)
	}
	j.Promoted = nil
	if err := restorestate.WriteJournal(f.dataDir, &j, time.Now()); err != nil {
		t.Fatal(err)
	}
	if j2, _, _ := restorestate.ReadJournal(f.dataDir); j2.IsPromoted(1) {
		t.Fatalf("the test could not take the promotion back: %+v", j2)
	}

	h.calls = nil
	if rb := f.end(KindRestoreRollback, in); rb.State != task.Done {
		t.Fatalf("the rollback: %s %+v", rb.State, rb.Error)
	}
	if got := strings.Join(h.calls, ","); got != "release" {
		t.Fatalf("the clients were not let in again, or too often: %q", got)
	}
	if n := f.count(); n != 2300 {
		t.Fatalf("the old instance has %d rows, want all 2300", n)
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker stayed after the rollback")
	}
	if row, _ := catalog.GetRestore(ctx, f.sys, restoreID); row.State != "rolledBack" || !strings.Contains(string(row.Result), `"cluster": true`) {
		t.Fatalf("the restore row: %q %s", row.State, row.Result)
	}

}

// The cleanup of a restore of a cluster that finished removes the old directory of every group, on request.
func TestTheCleanupOfARestoreOfAClusterRemovesTheOldDirectoryOfEveryGroup(t *testing.T) {
	f2 := newRIFixture(t)
	f2.fill()
	data2, _ := f2.in.Manager.DataDir(1)
	plan := restoreplan.Plan{Kind: restoreplan.KindCluster, Groups: []restoreplan.GroupPlan{{GroupID: 1, SystemIdentifier: f2.sysid, Backups: []string{f2.label}}}}
	tk2, id2 := f2.startCluster(&clusterHooks{})
	if tk2.State != task.Done {
		t.Fatalf("the restore: %s %+v", tk2.State, tk2.Error)
	}
	if _, err := os.Stat(data2 + ".before-restore-" + itoa(id2)); err != nil {
		t.Fatalf("the old directory was not kept: %v", err)
	}
	in2 := RestoreEndInput{RestoreID: id2, RepositoryID: f2.repoID, Plan: plan, Cluster: true, Role: "alice"}
	if cl := f2.end(KindRestoreCleanup, in2); cl.State != task.Done {
		t.Fatalf("the cleanup: %s %+v", cl.State, cl.Error)
	}
	if _, err := os.Stat(data2 + ".before-restore-" + itoa(id2)); err == nil {
		t.Fatal("the cleanup left the old directory")
	}
}
