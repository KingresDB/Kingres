// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package intransfer_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The rows of an incoming transfer, copied and applied, are written by a login of the requesting role: what the target table runs has that role as its user,
// also after it resets its role, and both writers refuse any other session. The progress row's fence still holds.
func TestIncomingWritesInTheSessionOfTheRole(t *testing.T) {
	ctx := context.Background()
	in := pgtest.StartNoCleanup(t, nil)
	t.Cleanup(in.Stop)
	svc := in.Connect(t, "postgres")
	run := func(c *pgx.Conn, sql string) {
		t.Helper()
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	run(svc, "ALTER SYSTEM SET wal_level = logical")
	if err := in.Manager.Stop(ctx, in.ID); err != nil {
		t.Fatal(err)
	}
	if err := in.Manager.Start(ctx, in.ID); err != nil {
		t.Fatal(err)
	}
	svc = in.Connect(t, "postgres")
	run(svc, "CREATE DATABASE src")
	source := in.Connect(t, "src")
	run(source, "CREATE TABLE public.t (id int PRIMARY KEY, v text)")
	run(source, "INSERT INTO public.t SELECT g, 'row' || g FROM generate_series(1, 20) g")
	for _, s := range []string{
		"CREATE ROLE own_u LOGIN NOSUPERUSER PASSWORD 'Own-Passw0rd-1'",
		"CREATE TABLE public.t (id int PRIMARY KEY, v text)",
		"ALTER TABLE public.t OWNER TO own_u",
		"CREATE TABLE public.who (u text)",
		"GRANT INSERT ON public.who TO own_u",
		"CREATE FUNCTION public.who_trg() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RESET ROLE; INSERT INTO public.who VALUES (current_user); RETURN NEW; END'",
		"CREATE TRIGGER who BEFORE INSERT ON public.t FOR EACH ROW EXECUTE FUNCTION public.who_trg()",
		"CREATE SCHEMA kingres_transfer",
		"CREATE TABLE kingres_transfer.progress (transfer_id bigint PRIMARY KEY, commit_lsn pg_lsn NOT NULL, term bigint NOT NULL, commit_seq bigint NOT NULL DEFAULT 0)",
		"INSERT INTO kingres_transfer.progress VALUES (42, '0/0', 5, 0)",
		"GRANT USAGE ON SCHEMA kingres_transfer TO own_u",
		"GRANT SELECT, UPDATE ON kingres_transfer.progress TO own_u",
	} {
		run(svc, s)
	}
	cfg := svc.Config().Copy()
	cfg.User, cfg.Password = "own_u", "Own-Passw0rd-1"
	own, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = own.Close(ctx) })

	seen := func(rows int) {
		t.Helper()
		var n int
		var users string
		if err := svc.QueryRow(ctx, "SELECT (SELECT count(*) FROM public.t), coalesce((SELECT string_agg(DISTINCT u, ',') FROM public.who), '')").Scan(&n, &users); err != nil {
			t.Fatal(err)
		}
		if n != rows || users != "own_u" {
			t.Fatalf("%d rows (want %d), written by %q", n, rows, users)
		}
	}
	copyWith := func(dst *pgx.Conn, term int64, n int) error {
		rc, err := intransfer.ConnectReplication(ctx, in.DSN("src"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rc.Close(ctx) }()
		_, err = intransfer.CopyTable(ctx, rc, dst, svc, 42, n, "own_u", intransfer.CopySpec{SourceSchema: "public", SourceName: "t",
			TargetSchema: "public", TargetName: "t", Columns: []string{"id", "v"}, FenceTerm: term})
		return err
	}
	if err := copyWith(svc, 5, 1); !errors.Is(err, intransfer.ErrNotRoleSession) {
		t.Fatalf("a copy on the service session: %v", err)
	}
	if err := copyWith(own, 4, 2); !errors.Is(err, intransfer.ErrCopyFenced) {
		t.Fatalf("a copy under an older term: %v", err)
	}
	if err := copyWith(own, 5, 3); err != nil {
		t.Fatal(err)
	}
	seen(20)

	tables := map[int]*applier.Table{1: {Schema: "public", Name: "t", Types: []string{"integer", "text"},
		Structure: &cce.Structure{ID: 1, Table: cce.TableName{Schema: "public", Name: "t"}, Columns: []cce.Column{{Name: "id", KeyOrdinal: 1}, {Name: "v"}}}}}
	ap := &applier.Applier{Planner: &applier.Planner{Tables: tables}, Store: applier.PGTransferStore{TransferID: 42}, Role: "own_u", OwnSession: true, Term: 5}
	txn := func(lsn uint64, id string) []*cce.Txn {
		return []*cce.Txn{{ID: id, Position: cce.PostgresPosition(lsn), Seq: lsn, Final: true,
			Events: []cce.Event{{Op: cce.OpInsert, StructureID: 1, After: cce.Row{cce.T(id), cce.T("applied")}}}}}
	}
	if _, err := ap.ApplyGroup(ctx, svc, txn(100, "100")); err == nil {
		t.Fatal("a group on the service session was applied")
	}
	ap.Known = nil
	if _, err := ap.ApplyGroup(ctx, own, txn(100, "100")); err != nil {
		t.Fatal(err)
	}
	seen(21)
	var seq int64
	if err := svc.QueryRow(ctx, "SELECT commit_seq FROM kingres_transfer.progress WHERE transfer_id = 42").Scan(&seq); err != nil || seq != 1 {
		t.Fatalf("the progress row: seq %d, %v", seq, err)
	}
}
