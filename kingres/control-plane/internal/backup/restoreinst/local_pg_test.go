// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreinst_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
)

// writeClusterJournal writes what the task of a cluster restore keeps on a server: the journal with the plan of group 0 and the marker.
func (r *rig) writeClusterJournal(restoreID int64) { r.writeJournalOf(restoreID, "cluster") }

// writeJournalOf writes the journal of a restore of the given kind ("cluster" or "instance", which has the marker of the scope group) for group 0.
func (r *rig) writeJournalOf(restoreID int64, kind string) {
	r.t.Helper()
	plan := restoreplan.Plan{Kind: restoreplan.KindCluster, Groups: []restoreplan.GroupPlan{{GroupID: 0, SystemIdentifier: r.lin.SystemIdentifier, Backups: []string{"b1"}}}}
	in, _ := json.Marshal(map[string]any{"restoreId": restoreID, "plan": plan})
	j := restorestate.Journal{RestoreID: restoreID, Kind: kind, Executor: "s1", Input: in}
	j.Mark("stop", "", time.Now())
	if err := restorestate.WriteJournal(r.stateDr, &j, time.Now()); err != nil {
		r.t.Fatal(err)
	}
	mk := restorestate.Marker{RestoreID: restoreID, Scope: restorestate.ScopeCluster}
	if kind == "instance" {
		mk = restorestate.Marker{RestoreID: restoreID, Scope: restorestate.ScopeGroup, GroupID: 0}
	}
	if err := restorestate.WriteMarker(r.stateDr, mk); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) localRollback(restoreID int64) (restoreinst.LocalRollbackReport, error) {
	locate := func(group int) ([]restoreinst.Located, error) {
		if group != 0 {
			return nil, nil
		}
		return []restoreinst.Located{{ID: 1, Role: "primary"}}, nil
	}
	req := restoreinst.LocalRollbackRequest{RestoreID: restoreID, Confirm: restoreinst.LocalRollbackConfirmation(restoreID), Reason: "the replay failed", Actor: "test"}
	return restoreinst.LocalRollback(context.Background(), r.stateDr, r.rs, r.in.Manager, locate, req, time.Now())
}

// The restore replays and pauses (the state of a cluster restore that failed at its replay or after it, before the promotion); the system database is not asked: the journal and
// the marker of the server are all the rollback reads.
func TestLocalRollbackOfARestoreThatPausedBeforeThePromotion(t *testing.T) {
	for _, kind := range []string{"cluster", "instance"} {
		t.Run(kind, func(t *testing.T) { localRollbackOfAPausedRestore(t, kind) })
	}
}

func localRollbackOfAPausedRestore(t *testing.T, kind string) {
	r := newRig(t)
	ctx := context.Background()
	ref, point, _, _, _, _ := r.fill()
	r.stop()
	data, _ := r.host.DataDir(1)
	marker := filepath.Join(data, "base", "kept-by-the-test")
	if err := os.WriteFile(marker, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := r.params(ref, engine.RecoveryTarget{Kind: engine.TargetName, Value: "rp1", Timeline: 1}, point)
	if err := r.rs.Prepare(ctx, p); err != nil {
		t.Fatal(err)
	}
	// what the task does at its stop step: the mark of the restore on the instance, then the swap and the replay to the point
	if err := r.in.Manager.SetRestoring(1, 7); err != nil {
		t.Fatal(err)
	}
	if err := r.rs.Swap(ctx, p, r.lin.Ref()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rs.StartPaused(ctx, p); err != nil {
		t.Fatal(err)
	}
	r.writeJournalOf(7, kind)
	// a wrong word changes nothing: the restored instance keeps running
	if _, err := restoreinst.LocalRollback(ctx, r.stateDr, r.rs, r.in.Manager, func(int) ([]restoreinst.Located, error) { return nil, nil }, restoreinst.LocalRollbackRequest{RestoreID: 7, Confirm: "7 abandon", Reason: "x"}, time.Now()); !errors.Is(err, restoreinst.ErrLocalConfirmation) {
		t.Fatalf("a wrong confirmation: %v", err)
	}
	if up, _ := r.host.Running(ctx, 1); !up {
		t.Fatal("a refused rollback stopped the restored instance")
	}

	rep, err := r.localRollback(7)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.PutBack) != 1 || len(rep.Instances) != 1 {
		t.Fatalf("report %+v", rep)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "old" {
		t.Fatalf("the old directory is not back: %v", err)
	}
	if _, ok := r.in.Manager.Restoring(1); ok {
		t.Fatal("the restoring mark is still on the instance")
	}
	if _, ok, _ := restorestate.ReadMarker(r.stateDr); ok {
		t.Fatal("the marker is still there")
	}
	j, ok, _ := restorestate.ReadJournal(r.stateDr)
	if !ok || !j.Done(restoreinst.LocalRollbackStep) {
		t.Fatalf("the journal does not record the rollback: %+v", j)
	}
	if _, err := os.Stat(data + ".failed-restore-7"); err != nil {
		t.Fatalf("the restored directory was not kept for the inspection: %v", err)
	}
	// the old instance runs on its own (the command started it) with all that it had, and takes writes
	c := r.conn()
	if n := r.count(c); n != 2300 {
		t.Fatalf("the old instance has %d rows, want all 2300", n)
	}
	r.exec(c, `INSERT INTO t SELECT g, 'after' FROM generate_series(9001, 9010) g`)
	var inRecovery bool
	if err := c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&inRecovery); err != nil || inRecovery {
		t.Fatalf("the old instance is in recovery: %v %v", inRecovery, err)
	}
	_ = c.Close(ctx)
	// a second run after the end changes nothing
	if rep, err := r.localRollback(7); err != nil || !rep.AlreadyDone {
		t.Fatalf("a run after the end: %+v %v", rep, err)
	}
}

// After the promotion the rollback is refused and the promoted instance is not touched.
func TestLocalRollbackAfterThePromotionIsRefused(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	ref, point, _, _, _, _ := r.fill()
	r.stop()
	data, _ := r.host.DataDir(1)
	p := r.params(ref, engine.RecoveryTarget{Kind: engine.TargetName, Value: "rp1", Timeline: 1}, point)
	if err := r.rs.Prepare(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := r.in.Manager.SetRestoring(1, 7); err != nil {
		t.Fatal(err)
	}
	if err := r.rs.Swap(ctx, p, r.lin.Ref()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rs.StartPaused(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rs.Promote(ctx, p); err != nil {
		t.Fatal(err)
	}
	// the journal copy of this server is the old one (it does not know of the promotion): the state file beside the instance does
	r.writeClusterJournal(7)
	if _, err := r.localRollback(7); !errors.Is(err, restoreinst.ErrLocalPromoted) {
		t.Fatalf("a rollback after the promotion: %v", err)
	}
	if up, _ := r.host.Running(ctx, 1); !up {
		t.Fatal("the refused rollback stopped the promoted instance")
	}
	if _, err := os.Stat(data + ".before-restore-7"); err != nil {
		t.Fatalf("the refused rollback touched the old directory: %v", err)
	}
	if _, ok, _ := restorestate.ReadMarker(r.stateDr); !ok {
		t.Fatal("the refused rollback lifted the marker")
	}
}
