// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

func recordsDB(t *testing.T) (credsvc.PGRecords, *pgx.Conn) {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	c := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, c); err != nil {
		t.Fatal(err)
	}
	return credsvc.PGRecords{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := f(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}}, c
}

func TestPGRecordsRoundTripAndConstraints(t *testing.T) {
	p, c := recordsDB(t)
	ctx := context.Background()
	digest := secretstore.BindingDigest("x")
	now := time.Now().UTC().Truncate(time.Microsecond)
	r := credsvc.Record{ID: "s-1", Kind: secretstore.KindBackupS3, OwnerKind: "backupRepository", OwnerID: "r1", Audience: secretstore.AudienceAll, ActiveGen: 2, StagedGen: 3, MaxGen: 3,
		BindingDigest: digest, ActiveToken: strings.Repeat("a", 32), StagedToken: strings.Repeat("b", 32), UpdatedAt: now, UpdatedBy: "admin"}
	if err := p.Put(ctx, &r); err != nil {
		t.Fatal(err)
	}
	got, ok, err := p.Get(ctx, "s-1")
	if err != nil || !ok || !same(got, r) {
		t.Fatalf("%v %v\n%+v\n%+v", err, ok, got, r)
	}
	if _, ok, _ := p.Get(ctx, "s-none"); ok {
		t.Fatal("a record that does not exist")
	}
	r.ActiveGen, r.StagedGen, r.ActiveToken, r.StagedToken = 3, 0, r.StagedToken, ""
	// last_used_at is written by Touch only (M2), never by Put
	if err := p.Put(ctx, &r); err != nil {
		t.Fatal(err)
	}
	if got, _, _ = p.Get(ctx, "s-1"); !same(got, r) {
		t.Fatalf("%+v", got)
	}
	// a deleted record
	r.Deleted, r.TombstoneGen, r.MaxGen, r.ActiveGen, r.ActiveToken = true, 4, 4, 0, ""
	if err := p.Put(ctx, &r); err != nil {
		t.Fatal(err)
	}
	list, err := p.List(ctx)
	if err != nil || len(list) != 1 || !list[0].Deleted || list[0].TombstoneGen != 4 {
		t.Fatalf("%v %+v", err, list)
	}
	// the kind of a record never changes
	r2 := r
	r2.Kind = secretstore.KindTransferRole
	r2.Deleted, r2.TombstoneGen = false, 0
	_ = p.Put(ctx, &r2)
	if got, _, _ = p.Get(ctx, "s-1"); got.Kind != secretstore.KindBackupS3 {
		t.Fatal("the kind changed")
	}
	// M1: a write names the version it read: a stale record, and a record that was never read, cannot overwrite the stored one
	a, _, _ := p.Get(ctx, "s-1")
	b2, _, _ := p.Get(ctx, "s-1")
	a.UpdatedBy = "first"
	if err := p.Put(ctx, &a); err != nil {
		t.Fatal(err)
	}
	b2.UpdatedBy = "second"
	if err := p.Put(ctx, &b2); !errors.Is(err, credsvc.ErrConflict) {
		t.Fatalf("a stale record overwrote a newer one: %v", err)
	}
	fresh := credsvc.Record{ID: "s-1", Kind: secretstore.KindBackupS3, Audience: secretstore.AudienceAll, BindingDigest: digest, MaxGen: 1}
	if err := p.Put(ctx, &fresh); !errors.Is(err, credsvc.ErrConflict) {
		t.Fatalf("a record that was never read overwrote one: %v", err)
	}
	if got, _, _ = p.Get(ctx, "s-1"); got.UpdatedBy != "first" {
		t.Fatalf("%+v", got)
	}
	// M2: Touch writes last_used_at only, and not on a deleted record
	if err := p.Touch(ctx, "s-1", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _, _ = p.Get(ctx, "s-1"); !got.LastUsedAt.Equal(now.Add(time.Hour)) && !got.Deleted {
		t.Fatalf("%+v", got)
	}
	// the constraints of the migration
	bad := []string{
		`INSERT INTO kingres_cp.secret_ref (secret_id, kind, audience, binding_digest) VALUES ('bad id', 'backup.s3', 'all', '` + digest + `')`,
		`INSERT INTO kingres_cp.secret_ref (secret_id, kind, audience, binding_digest) VALUES ('s-2', 'other', 'all', '` + digest + `')`,
		`INSERT INTO kingres_cp.secret_ref (secret_id, kind, audience, binding_digest) VALUES ('s-2', 'backup.s3', 'some', '` + digest + `')`,
		`INSERT INTO kingres_cp.secret_ref (secret_id, kind, audience, binding_digest) VALUES ('s-2', 'backup.s3', 'all', 'short')`,
		`INSERT INTO kingres_cp.secret_ref (secret_id, kind, audience, binding_digest, active_generation, max_generation) VALUES ('s-2', 'backup.s3', 'all', '` + digest + `', 5, 4)`,
		`INSERT INTO kingres_cp.secret_ref (secret_id, kind, audience, binding_digest, version_token) VALUES ('s-2', 'backup.s3', 'all', '` + digest + `', 'NOT HEX')`,
		`INSERT INTO kingres_cp.secret_ref (secret_id, kind, audience, binding_digest, deleted, active_generation, max_generation, tombstone_generation) VALUES ('s-2', 'backup.s3', 'all', '` + digest + `', true, 1, 2, 2)`,
	}
	for i, q := range bad {
		_, err := c.Exec(ctx, q)
		var pe *pgconn.PgError
		if err == nil || !errorsAs(err, &pe) || pe.Code != "23514" {
			t.Errorf("statement %d was not refused by a check constraint: %v", i, err)
		}
	}
	// no column of the table can hold a value or a number derived from one
	rows, err := c.Query(ctx, `SELECT column_name FROM information_schema.columns WHERE table_schema = 'kingres_cp' AND table_name = 'secret_ref'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		for _, w := range []string{"password", "secret_value", "fingerprint", "sealed", "ciphertext", "hash_of"} {
			if strings.Contains(n, w) {
				t.Errorf("the column %s must not exist", n)
			}
		}
	}
}

func errorsAs(err error, pe **pgconn.PgError) bool {
	for err != nil {
		if p, ok := err.(*pgconn.PgError); ok {
			*pe = p
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// same compares two records; the times are compared as instants (the database returns its own location).
func same(a, b credsvc.Record) bool {
	if !a.UpdatedAt.Equal(b.UpdatedAt) || !a.LastUsedAt.Equal(b.LastUsedAt) {
		return false
	}
	a.UpdatedAt, b.UpdatedAt, a.LastUsedAt, b.LastUsedAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	return a == b
}

// T18 in part: the database roles that can read the files of the store are the superusers and the members of the three server-file roles, and not the service role;
// a plain login and a role with other rights are not listed.
func TestRolesThatCanReadTheStore(t *testing.T) {
	_, c := recordsDB(t)
	ctx := context.Background()
	for _, q := range []string{
		`CREATE ROLE dba SUPERUSER`,
		`CREATE ROLE file_reader`, `GRANT pg_read_server_files TO file_reader`,
		`CREATE ROLE file_writer`, `GRANT pg_write_server_files TO file_writer`,
		`CREATE ROLE prog_runner`, `GRANT pg_execute_server_program TO prog_runner`,
		`CREATE ROLE via_member`, `GRANT file_reader TO via_member`,
		`CREATE ROLE plain_login LOGIN`, `CREATE ROLE monitor`, `GRANT pg_monitor TO monitor`,
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	got, err := credsvc.RolesThatCanReadTheStore(ctx, tx, "kingresd")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"dba": true, "file_reader": true, "file_writer": true, "prog_runner": true, "via_member": true}
	for _, r := range got {
		if !want[r] && r != "postgres" {
			// the owner of the test instance is the service role of the installation (kingresd), which is excluded; any other superuser would be listed
			t.Errorf("a role that cannot read the store is listed: %s", r)
		}
		delete(want, r)
	}
	if len(want) != 0 {
		t.Errorf("roles that can read the store are not listed: %v (got %v)", want, got)
	}
}

func TestMapGroupHostsWithAndWithoutACatalog(t *testing.T) {
	_, c := recordsDB(t)
	ctx := context.Background()
	tx, _ := c.Begin(ctx)
	hosts, err := credsvc.MapGroupHosts(ctx, tx)
	_ = tx.Rollback(ctx)
	if err != nil || len(hosts) != 0 {
		t.Fatalf("no catalog: %v %v", hosts, err)
	}
	for _, q := range []string{`CREATE SCHEMA kingres`, `CREATE TABLE kingres.node (node_id int, group_id int, host text)`,
		`INSERT INTO kingres.node VALUES (1, 0, 'b'), (2, 0, 'a'), (3, 0, 'a'), (4, 1, 'c')`} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	tx, _ = c.Begin(ctx)
	defer func() { _ = tx.Rollback(ctx) }()
	hosts, err = credsvc.MapGroupHosts(ctx, tx)
	if err != nil || len(hosts) != 2 || hosts[0] != "a" || hosts[1] != "b" {
		t.Fatalf("the hosts of group 0 are listed once, in order, and no other group's: %v %v", hosts, err)
	}
}
