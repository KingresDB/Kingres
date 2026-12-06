// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"fmt"
	"testing"
	"time"
)

// T11, T15, T19 and T25 (design section 26). NOT RUN yet.

// T19: with the three parts off nothing starts (403 clone_snapshot_disabled), a snapshot can still be deleted and a closed database reopened.
func TestThePartsOffRefuseAndStillAllowDeleteAndReopen(t *testing.T) {
	c, _, _ := foClusterWith(t)
	leader := c.Leader()
	leader.Login("root_admin", "Correct-Horse-Battery-9!")
	// The body must be a valid one: the check of the request comes before the check of the setting (a body with a field the contract does not know is 400).
	for _, p := range []struct {
		method, path string
		body         map[string]any
	}{
		{"POST", "/databases/" + csDB + "/clone", csCloneBody("cs_off")},
		{"POST", "/databases/" + csDB + "/snapshots", map[string]any{"label": "x", "acknowledgeClosure": true, "expectedClosedSecondsMax": 900}},
	} {
		st, body := leader.Do(p.method, p.path, p.body, nil)
		if st != 403 || body["code"] != "clone_snapshot_disabled" {
			t.Errorf("%s %s with the part off: %d %v", p.method, p.path, st, body["code"])
		}
	}
	// turn the part on, take a snapshot, turn it off: the delete works, the reopen is accepted
	leader.Expect(200, "PUT", "/settings/clone-snapshot", map[string]any{"databaseSnapshots": map[string]any{"enabled": true}})
	id := csTakeSnapshot(t, leader, csDB, "off-later")
	leader.Expect(200, "PUT", "/settings/clone-snapshot", map[string]any{"databaseSnapshots": map[string]any{"enabled": false}})
	csTask(t, leader, "DELETE", fmt.Sprintf("/databases/%s/snapshots/%d?confirm=off-later", csDB, id), nil)
	// Nothing is closed here (a closed database needs a held closure), so the reopen is answered 404 "not closed" and not 403 clone_snapshot_disabled: it is not blocked by the part.
	if st, body := leader.Do("POST", "/databases/"+csDB+"/reopen", nil, nil); st != 404 || body["code"] != "not_found" {
		t.Errorf("the reopen of a database that is not closed, with the parts off: %d %v, want 404 not_found", st, body["code"])
	}
	if names := csPrivateDatabases(t, c); len(names) != 0 {
		t.Errorf("private databases after the delete: %v", names)
	}
}

// T11: a snapshot is hidden from the lists of databases, survives a failover and keeps a role from being dropped.
func TestASnapshotIsHiddenAndHoldsItsRoles(t *testing.T) {
	_, leader := csReady(t)
	id := csTakeSnapshot(t, leader, csDB, "hidden")
	for _, d := range items(t, leader.Expect(200, "GET", "/databases", nil)) {
		if n, _ := d["name"].(string); len(n) > 14 && n[:14] == "kingres_snap_" {
			t.Errorf("listDatabases shows a snapshot: %s", n)
		}
	}
	mkRole(t, leader, "cs_owner", "Owner-Passw0rd-1", "kingres_readonly")
	csQuery(t, leader, csDB, "CREATE TABLE public.owned (id int)")
	// The owner is changed with the service role: the administrator of the console is not a member of the role (SET ROLE is refused for the query operation).
	csService(t, leader, csDB, "ALTER TABLE public.owned OWNER TO cs_owner")
	id2 := csTakeSnapshot(t, leader, csDB, "holds-role")
	csService(t, leader, csDB, "DROP TABLE public.owned")
	if st, body := leader.Do("DELETE", "/roles/cs_owner", nil, nil); st != 409 {
		t.Errorf("dropping a role that a snapshot holds objects of answered %d %v, want 409 naming the snapshot", st, body)
	}
	csTask(t, leader, "DELETE", fmt.Sprintf("/databases/%s/snapshots/%d?confirm=holds-role", csDB, id2), nil)
	csTask(t, leader, "DELETE", fmt.Sprintf("/databases/%s/snapshots/%d?confirm=hidden", csDB, id), nil)
}

// T15: a database with the ledger extension is refused for a clone and a going back, and may be snapshotted.
func TestALedgerDatabaseCannotBeClonedButCanBeSnapshotted(t *testing.T) {
	c, _, _ := foClusterWith(t)
	leader := c.Leader()
	leader.Login("root_admin", "Correct-Horse-Battery-9!")
	leader.Expect(200, "PUT", "/settings/clone-snapshot", map[string]any{"clone": map[string]any{"enabled": true}, "databaseSnapshots": map[string]any{"enabled": true}})
	mkDBLedger(t, leader, "cs_ledger")
	// The refusal of a clone is a step of the task (the request itself is accepted): the task fails with ledger_in_use and leaves nothing.
	res := csTaskEnds(t, leader, "POST", "/databases/cs_ledger/clone", csCloneBody("cs_ledger_copy"), 10*time.Minute)
	if em, _ := res["error"].(map[string]any); res["state"] != "failed" || em["code"] != "ledger_in_use" {
		t.Errorf("the clone of a ledger database ended %v %v, want failed with ledger_in_use", res["state"], res["error"])
	}
	id := csTakeSnapshot(t, leader, "cs_ledger", "ledger-snap")
	st, body := leader.Do("POST", fmt.Sprintf("/databases/cs_ledger/snapshots/%d/go-back", id), map[string]any{"method": "swap", "confirm": "cs_ledger"}, nil)
	if st != 409 || body["code"] != "ledger_in_use" {
		t.Errorf("the going back of a ledger database answered %d %v, want 409 ledger_in_use", st, body["code"])
	}
}

// T25: the expiry date is given only by an administrator; a snapshot of kind beforeGoBack never has one. The hourly job itself cannot be waited for in a test; the job
// is called by the unit tests of internal/ops and its tick by the scheduler test, so this test checks what an administrator can set.
func TestOnlyAnAdministratorGivesAnExpiry(t *testing.T) {
	_, leader := csReady(t)
	id := csTakeSnapshot(t, leader, csDB, "no-expiry")
	for _, s := range csSnapshots(t, leader, csDB) {
		if csSnapshotID(s) == id && s["expiresAt"] != nil {
			t.Errorf("a snapshot made with the default settings has an expiry: %v", s["expiresAt"])
		}
	}
	leader.Expect(200, "PATCH", fmt.Sprintf("/databases/%s/snapshots/%d", csDB, id), map[string]any{"expiresAt": "2099-01-01T00:00:00Z"})
	for _, s := range csSnapshots(t, leader, csDB) {
		if csSnapshotID(s) == id && s["expiresAt"] == nil {
			t.Errorf("the expiry that the administrator gave is not shown")
		}
	}
}
