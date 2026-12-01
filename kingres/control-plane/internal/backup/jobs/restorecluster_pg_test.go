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
	return seqmargin.Reading{seqKey: []int64{100, 250, 120}[(n-1)%3]}, nil
}
func (h *clusterHooks) RaiseSequences(_ context.Context, r []seqmargin.Raise) error {
	h.note("raise")
	h.raised = r
	return nil
}
func (h *clusterHooks) Reconcile(_ context.Context, id int64, own *clusterhooks.OwnTask) error {
	h.note("reconcile")
	h.owns = append(h.owns, own)
	return nil
}
func (h *clusterHooks) FirstPoint(context.Context) (string, error) {
	h.note("first point")
	return "kingres-rp-after-restore", nil
}

func (f *riFixture) startCluster(hooks ClusterHooks) (task.Task, int64) {
	f.t.Helper()
	ctx := context.Background()
	f.tasks.Hooks = hooks
	st, err := f.eng.ArchiveStatus(ctx, f.lin)
	if err != nil || st.LastArchived == "" {
		f.t.Fatalf("%+v %v", st, err)
	}
	point := "rp1"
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
	tk, restoreID := f.startCluster(h)
	if tk.State != task.Done {
		t.Fatalf("the restore: %s %+v (%s)", tk.State, tk.Error, tk.Detail)
	}
	if n := f.count(); n != 1500 {
		t.Fatalf("the restored group has %d rows, want the 1500 of the restore point (not the 2200 that were archived)", n)
	}
	// the order: the sequences are read, the clients are held, the sequences are read again, then the claim, the reconciliation, the resolution, the third reading and the raise,
	// the standbys, and at the end the clients are let in, the first point and the first backup
	if got := strings.Join(h.calls, ","); got != "sequences,hold,sequences,reconcile,claim ,reconcile,resolve,sequences,raise,standbys,release,first point,first backup" {
		t.Fatalf("the cluster hooks were called as %q", got)
	}
	// the restore's own task is handed to the reconciliation twice: when the map group is promoted (the restored system database is writable and has no row of it) and again
	// after the managers were restarted; the steps before the one that is running are done
	if len(h.owns) != 2 || h.owns[0] == nil || h.owns[1] == nil || h.owns[0].Task.ID != tk.ID || h.owns[0].Task.Kind != KindRestoreCluster || h.owns[0].Lease.Holder == "" || h.owns[0].LeaseFor <= 0 {
		t.Fatalf("the own task of the restore: %+v", h.owns)
	}
	for i, want := range []string{rcStepPromote, rcStepClaim} {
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
	if row.State != "completed" || json.Unmarshal(row.Result, &rep) != nil || rep.RestorePoint != "rp1" || rep.FirstPoint != "kingres-rp-after-restore" || rep.FirstBackup != 4242 ||
		!strings.Contains(rep.Sequences, "1 raised") || len(rep.OldDirs) != 1 || rep.OldDirs[0].Bytes == 0 {
		t.Fatalf("%s %+v", row.State, rep)
	}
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
