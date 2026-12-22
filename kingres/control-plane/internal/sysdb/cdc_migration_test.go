// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package sysdb_test

import (
	"context"
	"testing"
)

// The tables of phase 25 exist after the migration with the constraints of the design (section 14): the defaults of the owner decisions (on_truncate block, P25-6;
// on_blocked_table pause, P25-11), the closed lists, the cascade from a mirror to its rows, and one open cutover per mirror.
func TestCdcMigrationCreatesTheTables(t *testing.T) {
	c := migratedDB(t)
	ctx := context.Background()
	for _, tbl := range []string{"cdc_source", "cdc_mirror", "cdc_mirror_table", "cdc_mirror_object", "cdc_mirror_event", "cdc_driver_ack", "cdc_cutover"} {
		if !scalar[bool](t, c, "SELECT to_regclass($1) IS NOT NULL", "kingres_cp."+tbl) {
			t.Errorf("table %s is missing", tbl)
		}
	}
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.cdc_source (name, kind, host, port, database_name, user_name, sslmode, created_by, created_by_oid)
		VALUES ('src1', 'postgres', 'db.example', 5432, 'app', 'mirror', 'verify-full', 'root', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.cdc_mirror (name, source_id, database_name, state, options, created_by, created_by_oid)
		VALUES ('m1', (SELECT source_id FROM kingres_cp.cdc_source WHERE name = 'src1'), 'target', 'draft', '{}', 'root', 1)`); err != nil {
		t.Fatal(err)
	}
	if got := scalar[string](t, c, `SELECT on_truncate || ',' || on_blocked_table || ',' || name_case || ',' || snapshot_mode FROM kingres_cp.cdc_mirror WHERE name = 'm1'`); got != "block,pause,lower,auto" {
		t.Errorf("defaults: %s", got)
	}
	bad := map[string]string{
		"a source kind outside the six":      `INSERT INTO kingres_cp.cdc_source (name, kind, host, port, database_name, user_name, sslmode, created_by, created_by_oid) VALUES ('s2', 'sybase', 'h', 1, 'd', 'u', 'verify-full', 'r', 1)`,
		"a source that does not verify":      `INSERT INTO kingres_cp.cdc_source (name, kind, host, port, database_name, user_name, sslmode, created_by, created_by_oid) VALUES ('s3', 'mysql', 'h', 1, 'd', 'u', 'disable', 'r', 1)`,
		"a bad source name":                  `INSERT INTO kingres_cp.cdc_source (name, kind, host, port, database_name, user_name, sslmode, created_by, created_by_oid) VALUES ('Bad Name', 'mysql', 'h', 1, 'd', 'u', 'verify-full', 'r', 1)`,
		"a mirror state outside the list":    `UPDATE kingres_cp.cdc_mirror SET state = 'running'`,
		"on_truncate outside block or apply": `UPDATE kingres_cp.cdc_mirror SET on_truncate = 'ignore'`,
		"on_blocked_table outside the list":  `UPDATE kingres_cp.cdc_mirror SET on_blocked_table = 'stop'`,
		"a table state outside the list":     `INSERT INTO kingres_cp.cdc_mirror_table (mirror_id, source_schema, source_table, target_schema, target_table, kind, state, columns, structure_digest) SELECT mirror_id, 's', 't', 'public', 't', 'local', 'lost', '[]', 'd' FROM kingres_cp.cdc_mirror`,
	}
	for name, q := range bad {
		if _, err := c.Exec(ctx, q); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.cdc_mirror_table (mirror_id, source_schema, source_table, target_schema, target_table, kind, state, columns, structure_digest)
		SELECT mirror_id, 's', 't', 'public', 't', 'distributed', 'pending', '[]', 'd' FROM kingres_cp.cdc_mirror`); err != nil {
		t.Fatal(err)
	}
	// one mirror per target table of a database: a second mirror of the same target schema and name is a different row of the unique index, so the index is on the triple; the same
	// triple twice is refused
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.cdc_mirror_table (mirror_id, source_schema, source_table, target_schema, target_table, kind, state, columns, structure_digest)
		SELECT mirror_id, 's', 't2', 'public', 't', 'local', 'pending', '[]', 'd' FROM kingres_cp.cdc_mirror`); err == nil {
		t.Error("two source tables of one mirror have the same target")
	}
	plan := func(phase string) error {
		_, err := c.Exec(ctx, `INSERT INTO kingres_cp.cdc_cutover (mirror_id, phase, plan, plan_digest, planned_by, planned_by_oid) SELECT mirror_id, $1, '{}', 'x', 'root', 1 FROM kingres_cp.cdc_mirror`, phase)
		return err
	}
	if err := plan("plan"); err != nil {
		t.Fatal(err)
	}
	if err := plan("plan"); err == nil {
		t.Error("two open cutovers of one mirror")
	}
	if _, err := c.Exec(ctx, `UPDATE kingres_cp.cdc_cutover SET phase = 'superseded'`); err != nil {
		t.Fatal(err)
	}
	if err := plan("plan"); err != nil {
		t.Errorf("a new plan after the old one was superseded: %v", err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.cdc_mirror_object (mirror_id, side, kind, name, state) SELECT mirror_id, 'target', 'role', 'kingres_mirror_1', 'planned' FROM kingres_cp.cdc_mirror`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `DELETE FROM kingres_cp.cdc_mirror`); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"cdc_mirror_table", "cdc_mirror_object", "cdc_cutover"} {
		if n := scalar[int](t, c, "SELECT count(*) FROM kingres_cp."+tbl); n != 0 {
			t.Errorf("%s keeps %d rows after its mirror was deleted", tbl, n)
		}
	}
	// a source that a mirror uses cannot be deleted by accident
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.cdc_mirror (name, source_id, database_name, state, options, created_by, created_by_oid)
		VALUES ('m2', (SELECT source_id FROM kingres_cp.cdc_source WHERE name = 'src1'), 'target', 'draft', '{}', 'root', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `DELETE FROM kingres_cp.cdc_source`); err == nil {
		t.Error("a source with a mirror was deleted")
	}
}

// Migration 0063 (ADR 0086): the names of a mirror at its source are columns of its row, NULL for a mirror that is made without them (the old names), and checked when set.
func TestCdcMirrorNamesAreStoredWithTheMirror(t *testing.T) {
	c := migratedDB(t)
	ctx := context.Background()
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.cdc_source (name, kind, host, port, database_name, user_name, sslmode, created_by, created_by_oid)
		VALUES ('src1', 'postgres', 'db.example', 5432, 'app', 'mirror', 'verify-full', 'root', 1)`); err != nil {
		t.Fatal(err)
	}
	ins := func(name, extra string) error {
		_, err := c.Exec(ctx, `INSERT INTO kingres_cp.cdc_mirror (name, source_id, database_name, state, options, created_by, created_by_oid`+extra+`)
		VALUES ('`+name+`', (SELECT source_id FROM kingres_cp.cdc_source WHERE name = 'src1'), 'target', 'draft', '{}', 'root', 1`+map[bool]string{true: ", 'abcdef01', 4000100001", false: ""}[extra != ""]+`)`)
		return err
	}
	if err := ins("old", ""); err != nil {
		t.Fatal(err)
	}
	if got := scalar[bool](t, c, `SELECT name_tag IS NULL AND replica_id IS NULL FROM kingres_cp.cdc_mirror WHERE name = 'old'`); !got {
		t.Error("a mirror made without names has NULL names")
	}
	if err := ins("new", ", name_tag, replica_id"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET name_tag = 'NOTHEX!!' WHERE name = 'new'`); err == nil {
		t.Error("a bad tag was accepted")
	}
	if _, err := c.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET replica_id = 5 WHERE name = 'new'`); err == nil {
		t.Error("a replica id outside the derived range was accepted")
	}
}
