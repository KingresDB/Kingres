// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// A verification against a recorded digest (issue 63). The ids the API hands out are those of the stored digests of the cluster
// (kingres_cp.ledger_digest_view), not those of kingres.ledger_digest of a group, so another database is made first and digests of both are
// recorded interleaved: the ids of the two kinds then differ. The chain is checked against the document of the digest for the shard group of
// the chain; a digest that does not match makes the run failed (the extension's own record stays clean: it is of the chain alone), and the
// run is then not counted for sinceLastVerified, and the status says failed.
func TestLedgerVerificationAgainstARecordedDigest(t *testing.T) {
	e := shared(t)
	mk := func(name string) {
		e.mustTask(t, "POST", "/databases", map[string]any{"name": name, "ledger": map[string]any{"mode": "optIn"}})
		e.sql(t, name, "create table public.t (id int primary key, v text)")
		e.expect(t, 200, "PUT", "/databases/"+name+"/schemas/public/tables/t/ledger", map[string]any{"mode": "appendOnly"})
		e.sql(t, name, "insert into public.t values (1, 'a')")
	}
	mk("vdgother")
	mk("vdgdb")
	var otherID int64
	for i := 0; i < 3; i++ {
		d := e.expect(t, 201, "POST", "/databases/vdgother/ledger/digests", nil)
		otherID = int64(d["id"].(float64))
		e.sql(t, "vdgother", fmt.Sprintf("insert into public.t values (%d, 'x')", i+10))
	}
	d := e.expect(t, 201, "POST", "/databases/vdgdb/ledger/digests", nil)
	id := int64(d["id"].(float64))
	// the id of the view is not the number of the digest in the database of the extension
	var extID int64
	if err := e.serviceConn(t, "vdgdb").QueryRow(context.Background(), "select max(digest_id) from kingres.ledger_digest").Scan(&extID); err != nil {
		t.Fatal(err)
	}
	if id == extID {
		t.Fatalf("the ids of the view and of the extension are the same (%d): the test cannot tell them apart", id)
	}
	e.sql(t, "vdgdb", "insert into public.t values (2, 'b')")
	e.expect(t, 201, "POST", "/databases/vdgdb/ledger/digests", nil) // a later digest: the chain grew after the first

	// A digest that matches.
	task := e.mustTask(t, "POST", "/databases/vdgdb/ledger/verifications", map[string]any{"scope": "full", "checks": []string{"chain"}, "digestId": id})
	list := e.expect(t, 200, "GET", "/databases/vdgdb/ledger/verifications", nil)
	valid(t, "listLedgerVerifications", "200", list)
	run := list["items"].([]any)[0].(map[string]any)
	if run["taskId"] != task["id"] || run["state"] != "passed" || run["digestId"] != float64(id) {
		t.Fatalf("run against a matching digest: %v", run)
	}
	got := e.expect(t, 200, "GET", fmt.Sprintf("/databases/vdgdb/ledger/verifications/%d", int64(run["id"].(float64))), nil)
	valid(t, "getLedgerVerification", "200", got)
	if got["digestId"] != float64(id) {
		t.Errorf("get: %v", got)
	}
	if det := fmt.Sprint(e.expect(t, 200, "GET", fmt.Sprintf("/tasks/%d", int64(task["id"].(float64))), nil)["detail"]); !strings.Contains(det, "Checked against digest") {
		t.Logf("the task detail is not part of the contract; seen: %q", det)
	}

	// Two more blocks after the passed run: what sinceLastVerified must still cover after the failed run below.
	for i := 0; i < 2; i++ {
		e.sql(t, "vdgdb", fmt.Sprintf("insert into public.t values (%d, 'n')", 20+i))
		e.expect(t, 201, "POST", "/databases/vdgdb/ledger/digests", nil)
	}

	// Ids that cannot be used: unknown, below 1, and the id of another database's digest (it is a digest, but not of this database).
	for _, bad := range []any{999999, 0, -1, otherID} {
		st, o, _ := e.call("POST", "/databases/vdgdb/ledger/verifications", map[string]any{"digestId": bad}, nil)
		if st != 400 || problemCode(o) != "validation_failed" {
			t.Errorf("digestId %v: %d %v", bad, st, o)
		}
	}

	// The document of the digest is changed in the stored digests of the cluster (the system database, a superuser's session): its block hash no
	// longer matches the chain. ledger_verify of the extension does not see it (it compares the digests of its own table).
	sys := e.serviceConn(t, sysdb.Database)
	if _, err := sys.Exec(context.Background(), `update kingres_cp.ledger_digest_view
		set chains = jsonb_set(chains, '{0,document,block_hash}', to_jsonb(repeat('00', 32))) where digest_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	st, out, _ := e.call("POST", "/databases/vdgdb/ledger/verifications", map[string]any{"scope": "full", "digestId": id}, nil)
	if st != 202 {
		t.Fatalf("start: %d %v", st, out)
	}
	done := e.waitTask(t, out)
	if done["state"] != "failed" {
		t.Fatalf("task against a changed digest: %v", done)
	}
	if er, _ := done["error"].(map[string]any); er == nil || er["code"] != "ledger_digest_check_failed" || !strings.Contains(fmt.Sprint(er["message"]), fmt.Sprintf("does not match digest %d", id)) {
		t.Errorf("task error: %v", done["error"])
	}
	list = e.expect(t, 200, "GET", "/databases/vdgdb/ledger/verifications", nil)
	valid(t, "listLedgerVerifications", "200", list)
	run = list["items"].([]any)[0].(map[string]any)
	inc, _ := run["inconsistencies"].([]any)
	if run["state"] != "failed" || run["digestId"] != float64(id) || !strings.Contains(fmt.Sprint(inc), fmt.Sprintf("checked against digest %d", id)) {
		t.Errorf("run against a changed digest: %v", run)
	}
	// The extension's own record of that run says clean; the status and the next run must not take it for a pass.
	var recorded string
	if err := e.serviceConn(t, "vdgdb").QueryRow(context.Background(), "select state from kingres.ledger_verification order by verification_id desc limit 1").Scan(&recorded); err != nil || recorded != "clean" {
		t.Logf("the record of the extension: %q %v", recorded, err)
	}
	st2 := e.expect(t, 200, "GET", "/databases/vdgdb/ledger", nil)
	valid(t, "getLedgerStatus", "200", st2)
	if st2["verificationState"] != "failed" {
		t.Errorf("the status after a failed digest check: %v", st2["verificationState"])
	}
	// sinceLastVerified starts again after the last PASSED run, not after the failed one: the two new blocks are checked, not only the head
	e.mustTask(t, "POST", "/databases/vdgdb/ledger/verifications", map[string]any{"scope": "sinceLastVerified"})
	list = e.expect(t, 200, "GET", "/databases/vdgdb/ledger/verifications", nil)
	run = list["items"].([]any)[0].(map[string]any)
	if bc, _ := run["blocksChecked"].(float64); run["state"] != "passed" || run["digestId"] != nil || bc < 2 {
		t.Errorf("a run without a digest after it: %v", run)
	}
	e.mustTask(t, "DELETE", "/databases/vdgdb?confirm=vdgdb", nil)
	e.mustTask(t, "DELETE", "/databases/vdgother?confirm=vdgother", nil)
}
