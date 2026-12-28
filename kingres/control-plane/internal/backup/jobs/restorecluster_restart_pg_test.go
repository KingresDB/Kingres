// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// restartingHooks are the hooks of a cluster whose managers can be asked to exit (design 13.2 step 10).
type restartingHooks struct {
	clusterHooks
	othersErr, selfErr error
}

func (h *restartingHooks) RestartOthers(context.Context) error {
	h.note("restart others")
	return h.othersErr
}
func (h *restartingHooks) RestartSelf(context.Context) error {
	h.note("restart self")
	return h.selfErr
}

// The other managers are asked first and this one last, both before the reconciliation of the system database (the leader that comes back reads the restored one), and the
// journal records both so that the executor that comes back does not ask again.
func TestTheManagersAreRestartedAfterTheClaimAndBeforeTheReconciliation(t *testing.T) {
	f := newRIFixture(t)
	f.fill()
	f.storeRules()
	h := &restartingHooks{}
	tk, _ := f.startCluster(h)
	if tk.State != task.Done {
		t.Fatalf("%s %+v (%s)", tk.State, tk.Error, tk.Detail)
	}
	got := strings.Join(h.calls, ",")
	if !strings.Contains(got, "claim ,storeNetwork,restart others,restart self,reconcile,") {
		t.Fatalf("the hooks were called as %q", got)
	}
	j, ok, _ := restorestate.ReadJournal(f.dataDir)
	if !ok || !j.Done(stepOthersRestarted) || !j.Done(stepSelfRestarted) {
		t.Fatalf("the journal does not say that the managers were asked: %+v", j.Steps)
	}
}

// A manager that cannot be asked stops the restore before anything of the system database is touched; a restart of this kingresd that did not happen is asked for again.
func TestAManagerThatCannotBeAskedStopsTheRestoreBeforeTheReconciliation(t *testing.T) {
	f := newRIFixture(t)
	f.fill()
	h := &restartingHooks{othersErr: errors.New("the server b did not answer")}
	tk, _ := f.startCluster(h)
	// past the point of no return a failure pauses the restore
	if tk.State != task.Paused && tk.State != task.Failed {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	got := strings.Join(h.calls, ",")
	if strings.Count(got, "reconcile") != 1 || !strings.Contains(got, "restart others") || strings.Contains(got, "restart self") {
		t.Fatalf("the hooks were called as %q", got)
	}
	if j, _, _ := restorestate.ReadJournal(f.dataDir); j.Done(stepOthersRestarted) || j.Done(stepSelfRestarted) {
		t.Fatalf("a restart that failed is recorded as done: %+v", j.Steps)
	}
}

func TestARestartOfThisManagerThatDidNotHappenIsNotRecordedAsDone(t *testing.T) {
	f := newRIFixture(t)
	f.fill()
	h := &restartingHooks{selfErr: errors.New("the process cannot be signalled")}
	f.startCluster(h)
	j, _, _ := restorestate.ReadJournal(f.dataDir)
	if !j.Done(stepOthersRestarted) || j.Done(stepSelfRestarted) {
		t.Fatalf("%+v", j.Steps)
	}
	if strings.Count(strings.Join(h.calls, ","), "reconcile") != 1 {
		t.Fatal("the system database was reconciled again although this kingresd was not restarted")
	}
}
