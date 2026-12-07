// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

func markerOn(t *testing.T, dir string, m restorestate.Marker) {
	t.Helper()
	if err := restorestate.WriteMarker(dir, m); err != nil {
		t.Fatal(err)
	}
}

// The task engine of kingresd refuses at the submission, and keeps from running, the kinds that a marker forbids; with no marker nothing is refused; the answer is the 409
// restore_in_progress.
func TestTheEngineOfKingresdFollowsTheMarkerOfTheServer(t *testing.T) {
	dir := t.TempDir()
	guard, gate := restoreSubmitGuard(dir), restoreTaskGate(dir)
	in := json.RawMessage(`{"groups":[1]}`)
	if err := guard("server.failover", in); err != nil || !gate(task.Task{Kind: "server.failover", Input: in}) {
		t.Fatalf("no marker: %v", err)
	}
	markerOn(t, dir, restorestate.Marker{RestoreID: 5, Scope: restorestate.ScopeGroup, GroupID: 2})
	// an instance restore of group 2: a failover of group 1 goes on, a failover of group 2 and a server operation do not
	if err := guard("server.failover", in); err != nil || !gate(task.Task{Kind: "server.failover", Input: in}) {
		t.Fatalf("a failover of another group was refused: %v", err)
	}
	both := json.RawMessage(`{"groups":[1,2]}`)
	err := guard("server.failover", both)
	var xe *task.ExcludedError
	if !errors.As(err, &xe) || xe.Problem().Code != problem.RestoreInProgress || gate(task.Task{Kind: "server.failover", Input: both}) {
		t.Fatalf("a failover of the group that is restored: %v", err)
	}
	if err := guard("rebalance", nil); err == nil || gate(task.Task{Kind: "rebalance"}) {
		t.Fatal("a rebalance under an instance restore")
	}
	if err := guard("backup.restore.rollback", nil); err != nil || !gate(task.Task{Kind: "backup.restore.rollback"}) {
		t.Fatalf("the restore itself is refused by its own marker: %v", err)
	}
	if err := restorestate.RemoveMarker(dir, 5); err != nil {
		t.Fatal(err)
	}
	markerOn(t, dir, restorestate.Marker{RestoreID: 6, Scope: restorestate.ScopeCluster})
	for _, k := range []string{"server.failover", "replication.restorePreferredPrimaries", "server.add", "config.apply", "cluster.upgrade"} {
		if guard(k, in) == nil || gate(task.Task{Kind: k, Input: in}) {
			t.Errorf("%s under a cluster restore", k)
		}
	}
}

// The election of the manager is the failover of the map group: no server takes the manager role while a restore holds the map group (a cluster restore, always; an instance
// restore only of group 0, which is part of the cluster restore). The request that asks for it and the call that begins it on the candidate refuse alike.
func TestNoServerTakesTheManagerRoleWhileARestoreHoldsTheMapGroup(t *testing.T) {
	m, _ := abandonRig(t)
	m.dataDir = t.TempDir()
	ctx := context.Background()
	if err := m.restoreHolds(); err != nil {
		t.Fatalf("no marker: %v", err)
	}
	markerOn(t, m.dataDir, restorestate.Marker{RestoreID: 9, Scope: restorestate.ScopeGroup, GroupID: 3})
	if err := m.restoreHolds(); err != nil {
		t.Fatalf("the restore of another group holds the map group: %v", err)
	}
	if err := restorestate.RemoveMarker(m.dataDir, 9); err != nil {
		t.Fatal(err)
	}
	markerOn(t, m.dataDir, restorestate.Marker{RestoreID: 10, Scope: restorestate.ScopeCluster})
	var p *problem.Problem
	if err := m.restoreHolds(); !errors.As(err, &p) || p.Code != problem.RestoreInProgress {
		t.Fatalf("%v", err)
	}
	if err := m.begin(ctx, mapStartBody{Server: "s1"}); !errors.As(err, &p) || p.Code != problem.RestoreInProgress {
		t.Fatalf("the candidate began the bootstrap: %v", err)
	}
	if _, err := m.Start(ctx, "alice", opID, "s1", failover.Request{Mode: failover.ModeHard}); !errors.As(err, &p) || p.Code != problem.RestoreInProgress {
		t.Fatalf("the request was taken: %v", err)
	}
}
