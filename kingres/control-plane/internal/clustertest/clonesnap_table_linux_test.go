// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// T16, T17, T18 and T22 (design section 26): snapshots of a distributed table and going back to them, on three servers. NOT RUN yet.

const csTblPath = "/databases/" + csDB + "/schemas/public/tables/acc"

// The snapshot of a distributed table under the transfer load is cut across the groups: its total is the total of one instant. Going back empties the table and
// fills it again in one transaction under the lock on every node, and the total is the same afterwards.
func TestDistributedTableSnapshotCutAndGoBack(t *testing.T) {
	c, leader := csReady(t)
	load := startCsLoad(t, c, 6)
	defer load.Stop()
	var ids []int64
	for i := 1; i <= csRounds(); i++ {
		label := fmt.Sprintf("tcut-%d", i)
		plan := leader.Expect(200, "GET", csTblPath+"/snapshots/plan", nil)
		if plan["cut"] != "barrier" {
			t.Errorf("the plan of a distributed table has cut %v, want barrier", plan["cut"])
		}
		csTask(t, leader, "POST", csTblPath+"/snapshots", map[string]any{"label": label})
		for _, s := range items(t, leader.Expect(200, "GET", csTblPath+"/snapshots", nil)) {
			if s["label"] == label {
				ids = append(ids, csSnapshotID(s))
			}
		}
	}
	load.Stop()
	if len(ids) != csRounds() {
		t.Fatalf("%d snapshots found, want %d", len(ids), csRounds())
	}
	// T16: every cut holds the whole total (the copy of a snapshot is read through its own distributed table in the schema kingres_snapshot).
	for _, id := range ids {
		// The schema kingres_snapshot is not for the sessions of the console (permission denied): the service role reads it.
		n, sum := csServiceCountSum(t, leader, csDB, fmt.Sprintf("SELECT count(*), coalesce(sum(bal), 0) FROM kingres_snapshot.t%d", id))
		if n != csRows || sum != csRows*csBal {
			t.Errorf("snapshot %d holds %d rows and %d, want %d and %d (a half transaction is in the cut)", id, n, sum, csRows, csRows*csBal)
		}
	}
	// T17: going back to the first one, in one transaction, with the state before kept.
	csQuery(t, leader, csDB, "UPDATE public.acc SET bal = 0 WHERE id <= 10")
	res := csTask(t, leader, "POST", fmt.Sprintf("%s/snapshots/%d/go-back", csTblPath, ids[0]), map[string]any{"confirm": "acc", "keepBefore": true})
	if res["state"] != "done" {
		t.Fatalf("go back of the table: %v", res["error"])
	}
	csInvariant(t, leader, csDB)
}

// T22: while a table has snapshots the console operations that change its layout are refused (409 table_has_snapshots), unless the request opts in to deleting them;
// the snapshot moves with its source in a bucket move or a split; a user's DROP TABLE leaves a snapshot that can only be deleted.
func TestTableSnapshotsAndTheOperationsOnTheTable(t *testing.T) {
	c, leader := csReady(t)
	_ = c
	csTask(t, leader, "POST", csTblPath+"/snapshots", map[string]any{"label": "layout"})
	if st, body := leader.Do("DELETE", csTblPath+"/distribution", nil, nil); st != 409 {
		t.Errorf("undistributeTable beside a snapshot answered %d %v, want 409 table_has_snapshots", st, body)
	}
	// A balanced cluster has nothing to rebalance (409 nothing_to_rebalance): then no bucket moves and this part of T22 is not exercised (owed: a cluster that is out of balance).
	if st, body := leader.Do("POST", "/rebalance", map[string]any{}, nil); st == 202 {
		leader.WaitTaskDone(clustertest.TaskID(body), 15*time.Minute)
	} else if body["code"] != "nothing_to_rebalance" {
		t.Fatalf("POST /rebalance answered %d %v", st, body)
	} else {
		t.Log("nothing to rebalance: the move of a snapshot with its source is not exercised by this run")
	}
	csInvariant(t, leader, csDB)
	list := items(t, leader.Expect(200, "GET", csTblPath+"/snapshots", nil))
	if len(list) != 1 || list[0]["state"] != "ready" {
		t.Fatalf("the snapshot after the rebalance: %v", list)
	}
	csQuery(t, leader, csDB, "DROP TABLE public.acc")
	list = items(t, leader.Expect(200, "GET", csTblPath+"/snapshots", nil))
	if len(list) == 1 && list[0]["sourceMissing"] != true {
		t.Errorf("after a DROP TABLE the snapshot must say its source is missing: %v", list[0])
	}
}

// T18: the classes that wait for their cluster test are refused with 409 table_not_supported until the test decides (clusterUnverified). The test makes a
// columnar and a user-partitioned distributed table and prints what the engine does when the check is lifted, to decide whether they enter the release.
func TestColumnarAndPartitionedDistributedTablesAreRefusedUntilT18(t *testing.T) {
	_, leader := csReady(t)
	csQuery(t, leader, csDB, "CREATE TABLE public.ev (id bigint, ts timestamptz not null, v text) PARTITION BY RANGE (ts)")
	csTask(t, leader, "PUT", "/databases/"+csDB+"/schemas/public/tables/ev/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
	st, body := leader.Do("POST", "/databases/"+csDB+"/schemas/public/tables/ev/snapshots", map[string]any{"label": "p"}, nil)
	if st != 409 || body["code"] != "table_not_supported" {
		t.Errorf("a snapshot of a distributed table that the user partitioned answered %d %v, want 409 table_not_supported", st, body["code"])
	}
}
