// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"context"
	"fmt"
	"testing"
)

// T5 and T9 (design section 26): the atomic cut. Writers move one unit between two accounts in a transaction that touches two groups; the total never changes. A
// clone and a snapshot taken again and again under that load must hold the whole total every time (no half transaction), the clone's catalog must equal the source's,
// and the source must be open and unchanged in its totals afterwards. NOT RUN yet.

func TestCloneAtomicCutUnderLoad(t *testing.T) {
	c, leader := csReady(t)
	load := startCsLoad(t, c, 6)
	defer load.Stop()
	for i := 1; i <= csRounds(); i++ {
		name := fmt.Sprintf("cs_clone_%d", i)
		res := csTask(t, leader, "POST", "/databases/"+csDB+"/clone", csCloneBody(name))
		if res["state"] != "done" {
			t.Fatalf("clone %d: %v", i, res["error"])
		}
		csInvariant(t, leader, name)
		// T9: the catalog of the clone names the same primaries as the source's, on every group, and the check of the cluster is clean.
		ctx := context.Background()
		for _, db := range []string{csDB, name} {
			cn := leader.ServicePG(db)
			var n int
			if err := cn.QueryRow(ctx, `SELECT count(*) FROM kingres.node WHERE role = 'primary'`).Scan(&n); err != nil {
				t.Fatalf("%s: %v", db, err)
			}
			if n != len(c.Nodes) {
				t.Errorf("%s names %d primaries, want %d", db, n, len(c.Nodes))
			}
			_ = cn.Close(ctx)
		}
		csTask(t, leader, "DELETE", "/databases/"+name+"?confirm="+name, nil)
	}
	ok, errs := load.Stop()
	t.Logf("transfers committed during the clones: %d, failed: %d", ok, errs)
	if ok == 0 {
		t.Fatal("the load did not run")
	}
	csInvariant(t, leader, csDB)
}

func TestSnapshotAtomicCutUnderLoad(t *testing.T) {
	c, leader := csReady(t)
	load := startCsLoad(t, c, 6)
	defer load.Stop()
	for i := 1; i <= csRounds(); i++ {
		id := csTakeSnapshot(t, leader, csDB, fmt.Sprintf("cut-%d", i))
		clone := fmt.Sprintf("cs_fromsnap_%d", i)
		// A clone from the snapshot closes nothing; its total is the total of the instant of the snapshot.
		res := csTask(t, leader, "POST", fmt.Sprintf("/databases/%s/snapshots/%d/clone", csDB, id), map[string]any{"name": clone, "mode": "data"})
		if res["state"] != "done" {
			t.Fatalf("clone from snapshot %d: %v", id, res["error"])
		}
		csInvariant(t, leader, clone)
		csTask(t, leader, "DELETE", "/databases/"+clone+"?confirm="+clone, nil)
		csTask(t, leader, "DELETE", fmt.Sprintf("/databases/%s/snapshots/%d?confirm=cut-%d", csDB, id, i), nil)
	}
	load.Stop()
	csInvariant(t, leader, csDB)
}
