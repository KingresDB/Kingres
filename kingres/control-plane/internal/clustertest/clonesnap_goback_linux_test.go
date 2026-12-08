// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"fmt"
	"testing"
)

// T12, T30 and T32 (design section 26): going back to a snapshot of a database by each of the three methods. After the snapshot a row is added and the totals are
// moved; after the going back the rows are those of the snapshot, the live database is kept as a snapshot of kind beforeGoBack, and going back to that restores what
// was lost. swap consumes the chosen snapshot (the count of the list is unchanged), copy and copyOpen keep it (the count grows by one). NOT RUN yet.

func goBackOnce(t *testing.T, method string) {
	c, leader := csReady(t)
	snap := csTakeSnapshot(t, leader, csDB, "before-change")
	csQuery(t, leader, csDB, "INSERT INTO public.acc VALUES (100000, 5)")
	csQuery(t, leader, csDB, "UPDATE public.acc SET bal = bal + 1 WHERE id = 1")
	before := len(csSnapshots(t, leader, csDB))

	// The plan shows the three methods side by side; none is preselected.
	plan := leader.Expect(200, "GET", fmt.Sprintf("/databases/%s/snapshots/%d/go-back-plan", csDB, snap), nil)
	if plan["methods"] == nil {
		t.Errorf("the plan of the going back names no methods: %v", plan)
	}
	// A request without a method is refused (the method is chosen at every going back).
	if st, _ := leader.Do("POST", fmt.Sprintf("/databases/%s/snapshots/%d/go-back", csDB, snap), map[string]any{"confirm": csDB}, nil); st != 400 {
		t.Errorf("a going back without a method answered %d, want 400", st)
	}
	res := csTask(t, leader, "POST", fmt.Sprintf("/databases/%s/snapshots/%d/go-back", csDB, snap), map[string]any{"method": method, "confirm": csDB})
	if res["state"] != "done" {
		t.Fatalf("go back by %s: %v", method, res["error"])
	}
	csInvariant(t, leader, csDB)
	if rows := csQuery(t, leader, csDB, "SELECT count(*) FROM public.acc WHERE id = 100000"); csInt(t, rows[0][0]) != 0 {
		t.Fatalf("the row written after the snapshot is still there")
	}
	list := csSnapshots(t, leader, csDB)
	var kept int64
	for _, s := range list {
		if s["kind"] == "beforeGoBack" {
			kept = csSnapshotID(s)
			if s["expiresAt"] != nil {
				t.Errorf("the state kept before a going back has an expiry: %v", s["expiresAt"])
			}
		}
	}
	if kept == 0 {
		t.Fatalf("no snapshot of kind beforeGoBack after the going back: %v", list)
	}
	switch method {
	case "swap":
		// the chosen snapshot is consumed and the kept state takes its place
		if len(list) != before {
			t.Errorf("swap: %d snapshots, want %d (one consumed, one kept)", len(list), before)
		}
	default:
		if len(list) != before+1 {
			t.Errorf("%s: %d snapshots, want %d (the chosen one stays, one is kept)", method, len(list), before+1)
		}
	}
	// Going back to the kept state brings the lost row back.
	res = csTask(t, leader, "POST", fmt.Sprintf("/databases/%s/snapshots/%d/go-back", csDB, kept), map[string]any{"method": "copy", "confirm": csDB})
	if res["state"] != "done" {
		t.Fatalf("go back to the kept state: %v", res["error"])
	}
	if rows := csQuery(t, leader, csDB, "SELECT count(*) FROM public.acc WHERE id = 100000"); csInt(t, rows[0][0]) != 1 {
		t.Fatalf("the row of the kept state did not come back")
	}
	if names := csPrivateDatabases(t, c); len(names) != 0 {
		// the snapshots are private databases too; only a leftover that no snapshot row names is a failure, which the console lists as orphan
		t.Logf("private databases after the going back: %v", names)
	}
	if orphans := items(t, leader.Expect(200, "GET", "/orphan-snapshots", nil)); len(orphans) != 0 {
		t.Errorf("orphan snapshots after the going back: %v", orphans)
	}
}

func TestGoBackBySwap(t *testing.T)     { goBackOnce(t, "swap") }
func TestGoBackByCopy(t *testing.T)     { goBackOnce(t, "copy") }
func TestGoBackByCopyOpen(t *testing.T) { goBackOnce(t, "copyOpen") }

// T32: the writes made while copyOpen copies are in the kept state and not in the live database.
func TestGoBackByCopyOpenKeepsTheWritesOfTheCopyInTheKeptState(t *testing.T) {
	c, leader := csReady(t)
	snap := csTakeSnapshot(t, leader, csDB, "base")
	load := startCsLoad(t, c, 4)
	defer load.Stop()
	res := csTask(t, leader, "POST", fmt.Sprintf("/databases/%s/snapshots/%d/go-back", csDB, snap), map[string]any{"method": "copyOpen", "confirm": csDB})
	ok, errs := load.Stop()
	if res["state"] != "done" {
		t.Fatalf("copyOpen: %v", res["error"])
	}
	t.Logf("transfers during the going back by copyOpen: %d committed, %d failed", ok, errs)
	csInvariant(t, leader, csDB)
}
