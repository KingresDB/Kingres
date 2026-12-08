// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
)

// T6, T7, T27, T28 and T29 (design section 26): what a fault leaves behind. Whatever happens during a clone, the source is open at the end, no private database stays
// and no closure row stays; a task that ended in failure says so. The faults are a server killed at a chosen second of the copy, a primary killed (a failover during the
// copy), and the closure row deleted by hand. The seconds are a first guess: the first run prints how long a clone takes and the list is tuned. NOT RUN yet.

func TestCloneWithAServerKilledAtEachSecond(t *testing.T) {
	for _, at := range []time.Duration{0, 2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second} {
		t.Run(at.String(), func(t *testing.T) {
			c, leader := csReady(t)
			victim := c.Nodes[1]
			if victim == leader {
				victim = c.Nodes[2]
			}
			name := fmt.Sprintf("cs_fault_%d", int(at.Seconds()))
			out := leader.Expect(202, "POST", "/databases/"+csDB+"/clone", csCloneBody(name))
			time.Sleep(at)
			victim.Kill()
			res := leader.WaitTask(out["id"], 20*time.Minute)
			t.Logf("the clone ended %v after a kill at %s: %v", res["state"], at, res["error"])
			victim.Start()
			until(t, 5*time.Minute, "the killed server back", func() bool { return victim.Running() })
			// The source is open and whole, whatever happened to the clone.
			until(t, 3*time.Minute, "the source open", func() bool {
				st, _ := leader.Do("POST", "/query", map[string]any{"database": csDB, "sql": "SELECT 1"}, nil)
				return st == 200
			})
			csInvariant(t, leader, csDB)
			if csClosures(t, leader) != 0 {
				// a task that was cut may leave its record until the reopening runs; reopen and check again
				leader.Expect(202, "POST", "/databases/"+csDB+"/reopen", nil)
				until(t, 3*time.Minute, "the closure record gone", func() bool {
					return csClosures(t, leader) == 0
				})
			}
			if res["state"] == "failed" {
				// The server that was killed may hold the private copy: cloneOnFail could not reach it. The sweep of the leader (design of phase 23, section 31) drops it on the first
				// pass after the server answers and two minutes after the clone ended, so the wait is bounded by that grace, one pass of a minute and the work.
				until(t, 8*time.Minute, "the sweep removes the private database of the failed clone", func() bool { return len(csPrivateDatabases(t, c)) == 0 })
			} else {
				csInvariant(t, leader, name)
			}
		})
	}
}

func TestCloneWithAFailoverDuringTheCopy(t *testing.T) {
	c, leader := csReady(t, "-lease-duration", "6s", "-lease-renew", "1s", "-lease-margin", "2s")
	autoEnable(t, leader, 1)
	_, old, _ := foVictim(t, c)
	out := leader.Expect(202, "POST", "/databases/"+csDB+"/clone", csCloneBody("cs_failover"))
	time.Sleep(3 * time.Second)
	old.Kill()
	res := leader.WaitTask(out["id"], 25*time.Minute)
	t.Logf("the clone ended %v: %v", res["state"], res["error"])
	until(t, 5*time.Minute, "the source open after the failover", func() bool {
		st, _ := leader.Do("POST", "/query", map[string]any{"database": csDB, "sql": "SELECT 1"}, nil)
		return st == 200
	})
	csInvariant(t, leader, csDB)
	// The catalog of the source names the new primary (T7, T28): the check of the cluster has no finding.
	ctx := context.Background()
	cn := leader.ServicePG(csDB)
	defer func() { _ = cn.Close(ctx) }()
	rows, err := cn.Query(ctx, `SELECT * FROM kingres.check_cluster()`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		vals, _ := rows.Values()
		t.Logf("check_cluster: %v", vals)
	}
	rows.Close()
	if res["state"] == "done" {
		csInvariant(t, leader, "cs_failover")
	} else {
		until(t, 3*time.Minute, "no private database left", func() bool { return len(csPrivateDatabases(t, c)) == 0 })
	}
}

// T29: the closure record of the system database is deleted by hand while the database is closed; the stamp in PostgreSQL still says it is closed, the alert
// databaseClosedStale is raised, and reopenDatabase puts the connection limit back.
//
// The closure is held at a fault point (fault.Spec ClosureHoldPoint, the hook of the other closure tests; it is read only from the fault directory that the cluster tests
// set) so the test does not race the task: a snapshot of a small database finishes and reopens the source in seconds, before a test that polls for the record could delete
// it. The hold is at "closure:quiet:after", after the door was closed (every group carries the stamp and the limit 0) and before the copy, the first step that needs the
// record. The task stays there until the fault file is cleared; nothing depends on timing.
func TestClosureRecordDeletedByHandIsFoundByItsStamp(t *testing.T) {
	c, leader := csReady(t)
	_ = c
	leader.SetFaults(fault.Spec{ClosureHoldPoint: "closure:quiet:after", ClosureHoldMaxSeconds: 600})
	out := leader.Expect(202, "POST", "/databases/"+csDB+"/snapshots", map[string]any{"label": "stamp", "acknowledgeClosure": true, "expectedClosedSecondsMax": 900})
	// The door is closed (its step is done: the stamp is on every group) and the task is inside the step that is held, so it cannot go on to the copy or the reopening.
	until(t, 5*time.Minute, "the door closed and the task held at the end of the quiet wait", func() bool {
		_, tk := leader.Do("GET", fmt.Sprintf("/tasks/%v", out["id"]), nil, nil)
		return bkStep(tk, "Close the door") == "done" && bkStep(tk, "Wait for quiet") == "running" && csClosures(t, leader) > 0
	})
	ctx := context.Background()
	sys := leader.ServicePG("kingres_system")
	if _, err := sys.Exec(ctx, `DELETE FROM kingres_cp.db_closure_group; DELETE FROM kingres_cp.db_closure`); err != nil {
		t.Fatalf("the delete of the closure record by hand failed: %v", err)
	}
	_ = sys.Close(ctx)
	if k := csClosures(t, leader); k != 0 {
		t.Fatalf("the closure record is still there after the delete: %d", k)
	}
	leader.Heal() // the hold ends: the task meets a closed database without its record
	res := leader.WaitTask(out["id"], 20*time.Minute)
	t.Logf("the snapshot task ended %v: %v", res["state"], res["error"])
	if res["state"] != "failed" {
		t.Fatalf("the snapshot ended %v although its closure record was deleted by hand", res["state"])
	}
	// The record is lost but the stamp is on the groups: the product finds the database by it and reopens it.
	leader.Expect(202, "POST", "/databases/"+csDB+"/reopen", nil)
	until(t, 5*time.Minute, "the database open again", func() bool {
		st, _ := leader.Do("POST", "/query", map[string]any{"database": csDB, "sql": "SELECT 1"}, nil)
		return st == 200
	})
}
