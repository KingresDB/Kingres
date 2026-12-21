// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// Issue 105: a database restored from a dump has the ledger triggers of its tables and the history table, and no registry. RepairRestoredLedger puts the
// restored tables under the new chain, as the service role, and never touches a registered table.
func TestIntegrationRepairRestoredLedger(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	adm := in.Connect(t, "postgres")
	for _, db := range []string{"src", "dst"} {
		if _, err := adm.Exec(ctx, "CREATE DATABASE "+db); err != nil {
			t.Fatal(err)
		}
	}
	src, dst := in.Connect(t, "src"), in.Connect(t, "dst")
	if _, err := src.Exec(ctx, `CREATE EXTENSION kingres_ledger; CREATE SCHEMA s;
		CREATE TABLE s.accounts (id int PRIMARY KEY, name text); CREATE TABLE s.notes (id int PRIMARY KEY, body text); CREATE TABLE s.plain (id int)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Exec(ctx, `CREATE EXTENSION kingres_ledger`); err != nil {
		t.Fatal(err)
	}
	if err := o.EnableLedger(ctx, "src", "s", "accounts", api.EnableTableLedgerRequest{Mode: "appendOnly"}); err != nil {
		if strings.Contains(err.Error(), "shared_preload_libraries") || strings.Contains(err.Error(), "KL003") {
			t.Skipf("the test instance does not preload kingres_ledger: %v", err)
		}
		t.Fatal(err)
	}
	if err := o.EnableLedger(ctx, "src", "s", "notes", api.EnableTableLedgerRequest{Mode: "updatable"}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec(ctx, `INSERT INTO s.accounts VALUES (1,'a'),(2,'b'); INSERT INTO s.notes VALUES (1,'x'); UPDATE s.notes SET body = 'y'; INSERT INTO s.plain VALUES (1)`); err != nil {
		t.Fatal(err)
	}

	// The dump and the restore, as the issue does them (the schema kingres is left out; the target has the extension).
	bin := pgtest.BinDir()
	env := append(os.Environ(), "PGPASSWORD="+pgtest.Password)
	file := filepath.Join(t.TempDir(), "src.sql")
	common := []string{"-h", "127.0.0.1", "-p", strconv.Itoa(in.Port), "-U", instance.ServiceRole}
	dump := exec.Command(filepath.Join(bin, "pg_dump"), append(common, "--no-owner", "--no-privileges", "--exclude-schema=kingres", "-f", file, "-d", "src")...) //nolint:gosec // test
	dump.Env = env
	if out, err := dump.CombinedOutput(); err != nil {
		t.Fatalf("pg_dump: %v\n%s", err, out)
	}
	restore := exec.Command(filepath.Join(bin, "psql"), append(common, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-d", "dst", "-f", file)...) //nolint:gosec // test
	restore.Env = env
	if out, err := restore.CombinedOutput(); err != nil {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	one := func(sql string) int {
		t.Helper()
		var n int
		if err := dst.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	const ledgerTriggersInS = `SELECT count(*)::int FROM pg_trigger g JOIN pg_class c ON c.oid = g.tgrelid WHERE c.relnamespace = 's'::regnamespace AND g.tgname LIKE 'kingres_ledger%'`
	if n := one(ledgerTriggersInS); n != 8 {
		t.Fatalf("the restored database has %d ledger triggers, want 8", n)
	}
	// stuck, as the issue says
	if _, err := dst.Exec(ctx, `INSERT INTO s.accounts VALUES (9, 'z')`); err == nil {
		t.Fatal("a write to a restored ledger table was accepted")
	}
	if err := o.EnableLedger(ctx, "dst", "s", "accounts", api.EnableTableLedgerRequest{Mode: "appendOnly"}); err == nil {
		t.Fatal("ledger enable of a restored table was accepted")
	}

	req := func(mode, hist string) api.RepairRestoredTableLedgerRequest {
		return api.RepairRestoredTableLedgerRequest{Mode: mode, History: hist, AcknowledgeLedgerRestart: true}
	}
	// refused without a change
	if err := o.RepairRestoredLedger(ctx, "dst", "s", "accounts", api.RepairRestoredTableLedgerRequest{Mode: "appendOnly"}); codeOf(err) != problem.ValidationFailed {
		t.Fatalf("no acknowledgement: %v", err)
	}
	if err := o.RepairRestoredLedger(ctx, "src", "s", "accounts", req("appendOnly", "")); codeOf(err) != problem.Conflict {
		t.Fatalf("a registered table: %v", err)
	}
	if err := o.RepairRestoredLedger(ctx, "src", "s", "notes", req("updatable", "drop")); codeOf(err) != problem.Conflict {
		t.Fatalf("a registered updatable table: %v", err)
	}
	if err := o.RepairRestoredLedger(ctx, "dst", "s", "plain", req("appendOnly", "")); codeOf(err) != problem.Conflict {
		t.Fatalf("a table with no ledger triggers: %v", err)
	}
	if err := o.RepairRestoredLedger(ctx, "dst", "s", "nothere", req("appendOnly", "")); codeOf(err) != problem.NotFound {
		t.Fatalf("a missing table: %v", err)
	}
	var srcTriggers int
	if err := src.QueryRow(ctx, ledgerTriggersInS).Scan(&srcTriggers); err != nil || srcTriggers != 8 {
		t.Fatalf("the registered tables lost triggers: %d %v", srcTriggers, err)
	}
	if n := one(ledgerTriggersInS); n != 8 {
		t.Fatalf("a refused repair changed the restored tables: %d triggers", n)
	}

	// the repair
	if err := o.RepairRestoredLedger(ctx, "dst", "s", "accounts", req("appendOnly", "")); err != nil {
		t.Fatalf("accounts: %v", err)
	}
	if err := o.RepairRestoredLedger(ctx, "dst", "s", "notes", req("updatable", "")); err != nil {
		t.Fatalf("notes: %v", err)
	}
	if _, err := dst.Exec(ctx, `INSERT INTO s.accounts VALUES (3, 'c'); UPDATE s.notes SET body = 'z'`); err != nil {
		t.Fatalf("the repaired tables refuse writes: %v", err)
	}
	if n := one(`SELECT count(*)::int FROM kingres.ledger_table WHERE relid IN ('s.accounts'::regclass, 's.notes'::regclass)`); n != 2 {
		t.Fatalf("registered: %d", n)
	}
	if n := one(`SELECT count(*)::int FROM s.notes_history_old`); n != 1 {
		t.Fatalf("the restored history table was not kept under its new name: %d rows", n)
	}
	if n := one(`SELECT count(*)::int FROM kingres.ledger_verify()`); n != 0 {
		t.Fatalf("ledger_verify names %d problems", n)
	}
	var srcChain []byte
	if err := src.QueryRow(ctx, `SELECT chain_id FROM kingres.ledger_chain`).Scan(&srcChain); err != nil {
		t.Fatal(err)
	}
	var same bool
	if err := dst.QueryRow(ctx, `SELECT (SELECT chain_id FROM kingres.ledger_chain) = $1::bytea`, srcChain).Scan(&same); err != nil || same {
		t.Fatalf("the chain of the copy is the chain of the source: %v %v", same, err)
	}
	// a second repair: the table is registered now
	if err := o.RepairRestoredLedger(ctx, "dst", "s", "accounts", req("appendOnly", "")); codeOf(err) != problem.Conflict {
		t.Fatalf("a repaired table: %v", err)
	}
	// the drop variant on a second restore of the same dump
	if _, err := adm.Exec(ctx, `CREATE DATABASE dst2`); err != nil {
		t.Fatal(err)
	}
	dst2 := in.Connect(t, "dst2")
	if _, err := dst2.Exec(ctx, `CREATE EXTENSION kingres_ledger`); err != nil {
		t.Fatal(err)
	}
	restore2 := exec.Command(filepath.Join(bin, "psql"), append(common, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-d", "dst2", "-f", file)...) //nolint:gosec // test
	restore2.Env = env
	if out, err := restore2.CombinedOutput(); err != nil {
		t.Fatalf("restore 2: %v\n%s", err, out)
	}
	if err := o.RepairRestoredLedger(ctx, "dst2", "s", "notes", req("updatable", "drop")); err != nil {
		t.Fatalf("notes, drop: %v", err)
	}
	var left *string
	if err := dst2.QueryRow(ctx, `SELECT pg_catalog.to_regclass('s.notes_ledger_history')::text`).Scan(&left); err != nil || left == nil {
		t.Fatalf("the new history table is not there: %v %v", left, err)
	}
	if _, err := dst2.Exec(ctx, `SELECT 1 FROM s.notes_history_old`); err == nil {
		t.Fatal("the drop variant kept a history table")
	}
	// The owner can drop the triggers of the restored history table by hand (it is not registered, so it is not protected). Then the table is not known to be a
	// restored history table: drop is refused without a change, rename still works.
	if _, err := adm.Exec(ctx, `CREATE DATABASE dst3`); err != nil {
		t.Fatal(err)
	}
	dst3 := in.Connect(t, "dst3")
	if _, err := dst3.Exec(ctx, `CREATE EXTENSION kingres_ledger`); err != nil {
		t.Fatal(err)
	}
	restore3 := exec.Command(filepath.Join(bin, "psql"), append(common, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-d", "dst3", "-f", file)...) //nolint:gosec // test
	restore3.Env = env
	if out, err := restore3.CombinedOutput(); err != nil {
		t.Fatalf("restore 3: %v\n%s", err, out)
	}
	for _, trg := range []string{"kingres_ledger_block_modify", "kingres_ledger_block_truncate", "kingres_ledger_block_insert"} {
		if _, err := dst3.Exec(ctx, `DROP TRIGGER `+trg+` ON s.notes_ledger_history`); err != nil {
			t.Fatalf("the owner cannot drop %s of the restored history table: %v", trg, err)
		}
	}
	if err := o.RepairRestoredLedger(ctx, "dst3", "s", "notes", req("updatable", "drop")); codeOf(err) != problem.Conflict {
		t.Fatalf("drop of a history table without ledger triggers: %v", err)
	}
	var stillThere int
	if err := dst3.QueryRow(ctx, `SELECT count(*)::int FROM pg_trigger g JOIN pg_class c ON c.oid = g.tgrelid WHERE c.relname = 'notes' AND g.tgname LIKE 'kingres_ledger%'`).Scan(&stillThere); err != nil || stillThere != 2 {
		t.Fatalf("a refused repair changed the table: %d triggers %v", stillThere, err)
	}
	if err := o.RepairRestoredLedger(ctx, "dst3", "s", "notes", req("updatable", "rename")); codeOf(err) != problem.Conflict {
		t.Fatalf("rename of a history table without ledger triggers: %v", err)
	}
	var kept *string
	if err := dst3.QueryRow(ctx, `SELECT pg_catalog.to_regclass('s.notes_history_old')::text`).Scan(&kept); err != nil || kept != nil {
		t.Fatalf("a table without ledger triggers was renamed: %v %v", kept, err)
	}
	// A user table with the name of a history table, in an append_only repair: it is never touched.
	if _, err := dst3.Exec(ctx, `CREATE TABLE s.accounts_ledger_history (x int); INSERT INTO s.accounts_ledger_history VALUES (7)`); err != nil {
		t.Fatal(err)
	}
	if err := o.RepairRestoredLedger(ctx, "dst3", "s", "accounts", req("appendOnly", "rename")); err != nil {
		t.Fatalf("accounts on dst3: %v", err)
	}
	var x int
	if err := dst3.QueryRow(ctx, `SELECT x FROM s.accounts_ledger_history`).Scan(&x); err != nil || x != 7 {
		t.Fatalf("the user table was touched: %d %v", x, err)
	}
	if err := dst3.QueryRow(ctx, `SELECT count(*)::int FROM pg_class WHERE relname = 'accounts_history_old'`).Scan(&x); err != nil || x != 0 {
		t.Fatalf("the user table was renamed: %d %v", x, err)
	}
}
