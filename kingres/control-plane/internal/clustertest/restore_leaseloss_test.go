// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
)

// Design 13.2, the note of 2026-12-09. Every kingresd of the cluster is asked to exit and is started again by the unit while the restore goes on (the claim step). The
// kingresd of the executor, which holds the map group, finds no majority for the first seconds of its first lease rounds (here forced: its lease requests fail for 15 s after
// it was started), so the lease of the map group is lost and the instance, the restored system database, is stopped by the fence. The restore's own next steps need that
// database, so only the HA path can start it again once the lease is won: the mark of the restore must not refuse that start. Before the fix the instance stayed down for
// good ("a restore has this instance: it is started by the restore only"), login answered 503 and the restore never ended.
func TestALeaseLostRightAfterTheManagersRestartedDoesNotLeaveTheRestoredSystemDatabaseDown(t *testing.T) {
	e := bkCluster(t)
	bkInsert(t, e.leader, 1, 100)
	bkRun(t, e, "full")
	pid, _ := bkPoint(t, e)
	bkInsert(t, e.leader, 100, 150)
	e.leader.SetFaults(fault.Spec{LeaseBlackoutSeconds: 15, ForceEnforce: true})
	task, _ := bkClusterRestore(t, e, pid)
	bkWaitTask(t, e.leader, task, 15*time.Minute)
	bkRelogin(t, e.c)
	bkLogWatchdogs(t, e.c)
	if got := bkRows(t, e.leader, "items"); got != 99 {
		t.Fatalf("after the restore the cluster has %d rows, want the 99 of the restore point", got)
	}
}
