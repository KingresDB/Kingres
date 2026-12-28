// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
)

// The order of two restores on a server that is not the executor: the first ends with FenceDelete that keeps its journal, and the fence of the second is taken. A journal of a
// restore that still holds the server keeps refusing, and a restore that was rolled back here never holds it again.
func TestASecondRestoreIsNotRefusedByTheJournalOfTheFirst(t *testing.T) {
	ctx := context.Background()
	w := &Worker{DataDir: t.TempDir()}
	put := func(id int64) error {
		j := restorestate.Journal{RestoreID: id, Kind: "cluster", Executor: "a", Seq: 1}
		_, err := w.RestoreFence(ctx, RestoreFenceRequest{Op: FencePut, RestoreID: id, Marker: &restorestate.Marker{RestoreID: id, Scope: restorestate.ScopeCluster}, Journal: &j})
		return err
	}
	if err := put(1); err != nil {
		t.Fatal(err)
	}
	if err := put(2); err == nil {
		t.Fatal("restore 1 still holds this server")
	}
	if _, err := w.RestoreFence(ctx, RestoreFenceRequest{Op: FenceDelete, RestoreID: 1, KeepJournal: true}); err != nil {
		t.Fatal(err)
	}
	if err := put(2); err != nil {
		t.Fatalf("the second restore: %v", err)
	}
	if j, ok, _ := restorestate.ReadJournal(w.DataDir); !ok || j.RestoreID != 2 {
		t.Fatalf("%+v", j)
	}
	// the local rollback of restore 2: a copy of an older journal does not take its record away, and no fence holds the server again
	j, _, _ := restorestate.ReadJournal(w.DataDir)
	j.Mark(restorestate.StepRolledBackLocally, "", w.now())
	if err := restorestate.WriteJournal(w.DataDir, &j, w.now()); err != nil {
		t.Fatal(err)
	}
	if err := restorestate.StoreMirror(w.DataDir, restorestate.Journal{RestoreID: 2, Seq: j.Seq + 5}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := restorestate.ReadJournal(w.DataDir); !got.RolledBack() {
		t.Fatal("the record of the local rollback was lost")
	}
	if err := restorestate.RemoveMarker(w.DataDir, 2); err != nil {
		t.Fatal(err)
	}
	if err := put(2); err == nil {
		t.Fatal("a restore that was rolled back here holds the server again")
	}
}
