// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The private database of an incoming transfer is written only when pg_hba.conf shuts it, it belongs to the service role, and nothing that another role made in it
// could run as the service role: a progress schema made in advance, in any of its forms, and a table with a trigger, a rule or code of another role are refused.
func TestIntegrationIncomingDoorCheck(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	admin := in.Connect(t, "postgres")
	exec := func(c *pgx.Conn, sql ...string) {
		t.Helper()
		for _, q := range sql {
			if _, err := c.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	const priv = "kingres_transfer_5_0011223344556677"
	exec(admin, `CREATE ROLE door_u LOGIN PASSWORD 'pw'`, `CREATE DATABASE `+priv, `GRANT CONNECT, CREATE ON DATABASE `+priv+` TO door_u`)
	c := in.Connect(t, priv)
	exec(c, `GRANT USAGE, CREATE ON SCHEMA public TO door_u`)
	refused := func(want string) {
		t.Helper()
		if err := checkDoor(ctx, c, priv); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want a refusal with %q, got %v", want, err)
		}
	}
	refused("not shut")
	rule := instance.RejectTransferRule(priv, "door_u")
	rule.Closed = true
	if err := in.Manager.SetTransfer(1, instance.TransferRules{Revision: 1, Rules: []instance.TransferRule{rule}}); err != nil {
		t.Fatal(err)
	}
	if err := in.Manager.WriteHBA(1, nil, false); err != nil {
		t.Fatal(err)
	}
	// a session that was opened before the database was shut is ended
	cfg, err := pgx.ParseConfig(in.DSN(priv))
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Password = "door_u", "pw"
	old, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("the session before the reload: %v", err)
	}
	defer func() { _ = old.Close(ctx) }()
	if err := checkDoor(ctx, c, priv); err != nil {
		t.Fatalf("a clean database: %v", err)
	}
	if _, err := old.Exec(ctx, "SELECT 1"); err == nil {
		t.Error("the session of the role lives on")
	}
	exec(c, `CREATE SCHEMA kingres_transfer`, `CREATE TABLE kingres_transfer.progress (transfer_id bigint PRIMARY KEY, commit_lsn pg_lsn NOT NULL, term bigint NOT NULL, commit_seq bigint NOT NULL DEFAULT 0)`,
		`CREATE TABLE public.t (id int PRIMARY KEY, v int CHECK (v > 0))`)
	if err := checkDoor(ctx, c, priv); err != nil {
		t.Fatalf("the schema of the control plane: %v", err)
	}
	exec(c, `CREATE FUNCTION public.f() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NEW; END$$`, `ALTER FUNCTION public.f() OWNER TO door_u`,
		`CREATE FUNCTION public.g(int) RETURNS boolean LANGUAGE sql AS 'SELECT true'`, `ALTER FUNCTION public.g(int) OWNER TO door_u`)
	for _, x := range []struct{ make, unmake, want string }{
		{`CREATE TRIGGER t BEFORE UPDATE ON kingres_transfer.progress FOR EACH ROW EXECUTE FUNCTION public.f()`, `DROP TRIGGER t ON kingres_transfer.progress`, "has a trigger"},
		{`CREATE RULE r AS ON UPDATE TO kingres_transfer.progress DO ALSO SELECT 1`, `DROP RULE r ON kingres_transfer.progress`, "has a rule"},
		{`ALTER TABLE kingres_transfer.progress OWNER TO door_u`, `ALTER TABLE kingres_transfer.progress OWNER TO CURRENT_USER`, "not a table of the control plane"},
		{`ALTER SCHEMA kingres_transfer OWNER TO door_u`, `ALTER SCHEMA kingres_transfer OWNER TO CURRENT_USER`, "belongs to another role"},
		{`CREATE VIEW kingres_transfer.v AS SELECT 1`, `DROP VIEW kingres_transfer.v`, "not a table of the control plane"},
		{`CREATE TRIGGER u BEFORE INSERT ON public.t FOR EACH ROW EXECUTE FUNCTION public.f()`, `DROP TRIGGER u ON public.t`, "not trusted"},
		{`ALTER TABLE public.t ADD CONSTRAINT k CHECK (public.g(id))`, `ALTER TABLE public.t DROP CONSTRAINT k`, "not trusted"},
		{`ALTER DATABASE ` + priv + ` OWNER TO door_u`, `ALTER DATABASE ` + priv + ` OWNER TO CURRENT_USER`, "does not belong to the service role"},
	} {
		exec(c, x.make)
		refused(x.want)
		exec(c, x.unmake)
	}
	// a function or an operator of the role is refused also when no table reaches it: a later statement could name it
	refused("of a role that is not a superuser")
	exec(c, `DROP FUNCTION public.g(int)`, `DROP FUNCTION public.f()`,
		// the constructors of a range type belong to the type, and the right on the progress row that a role was given opens nothing to it
		`CREATE TYPE public.r AS RANGE (subtype = int4)`, `ALTER TYPE public.r OWNER TO door_u`,
		`GRANT USAGE ON SCHEMA kingres_transfer TO door_u`, `GRANT SELECT, UPDATE ON kingres_transfer.progress TO door_u`)
	if err := checkDoor(ctx, c, priv); err != nil {
		t.Fatalf("after all: %v", err)
	}
}
