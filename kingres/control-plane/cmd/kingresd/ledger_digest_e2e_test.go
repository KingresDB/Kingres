// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// A verification against a recorded digest (issue 63): the digest is read from kingres.ledger_digest and the chain is checked against it
// with ledger_verify_digest, as the service role. A digest that matches gives a passed run that names it; a digest that was changed
// in the table gives a failed run with a finding; an id that does not exist is refused before a task starts.
func TestLedgerVerificationAgainstARecordedDigest(t *testing.T) {
	e := shared(t)
	e.mustTask(t, "POST", "/databases", map[string]any{"name": "vdgdb", "ledger": map[string]any{"mode": "optIn"}})
	e.sql(t, "vdgdb", "create table public.t (id int primary key, v text)")
	e.expect(t, 200, "PUT", "/databases/vdgdb/schemas/public/tables/t/ledger", map[string]any{"mode": "appendOnly"})
	e.sql(t, "vdgdb", "insert into public.t values (1, 'a')")
	d := e.expect(t, 201, "POST", "/databases/vdgdb/ledger/digests", nil)
	id := int64(d["id"].(float64))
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

	// An id that does not exist, and ids that cannot be one: the existing validation problem, no task.
	for _, bad := range []any{999999, 0, -1} {
		st, o, _ := e.call("POST", "/databases/vdgdb/ledger/verifications", map[string]any{"digestId": bad}, nil)
		if st != 400 || problemCode(o) != "validation_failed" {
			t.Errorf("digestId %v: %d %v", bad, st, o)
		}
	}

	// (Since 0.3 the extension's own check also reports a recorded digest whose hash is not its block's, as digest_hash; the run says both.)
	// A digest row that does not match the chain (the table is append-only, so a superuser's session, which the library allows for one session, adds one
	// whose block hash is not the chain's): the run is failed and says which digest.
	sc := e.serviceConn(t, "vdgdb")
	if _, err := sc.Exec(context.Background(), "set kingres_ledger.allow_manual_write = on"); err != nil {
		t.Fatal(err)
	}
	var bad int64
	if err := sc.QueryRow(context.Background(), `insert into kingres.ledger_digest (generated_at, generated_by, height, block_hash, digest)
		select generated_at, generated_by, height, decode(repeat('00', 32), 'hex'), jsonb_set(digest, '{block_hash}', to_jsonb(repeat('00', 32))) from kingres.ledger_digest where digest_id = $1 returning digest_id`, id).Scan(&bad); err != nil {
		t.Fatal(err)
	}
	id = bad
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
	e.mustTask(t, "DELETE", "/databases/vdgdb", nil)
}
