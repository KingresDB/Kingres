// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// A real server loads the reject rule of an incoming transfer (pg_hba_file_rules shows both lines), refuses the login of the requesting role to the private
// database although the administrator accepts everybody, still lets another role and the service role in, and lets the role in again when the rule is removed.
func TestRejectRuleOnARealServer(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	m := in.Manager
	svc := in.Connect(t, "postgres")
	for _, q := range []string{
		`CREATE ROLE alice LOGIN PASSWORD 'pw-alice'`, `CREATE ROLE bob LOGIN PASSWORD 'pw-bob'`,
		`CREATE DATABASE kingres_transfer_9_aa`, `GRANT CONNECT ON DATABASE kingres_transfer_9_aa TO alice, bob`,
	} {
		if _, err := svc.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	acceptAll := []instance.HBARule{{Type: "host", Databases: []string{"all"}, Users: []string{"all"}, Address: "all", Method: "scram-sha-256"}}
	apply := func(tr instance.TransferRules) {
		t.Helper()
		if err := m.SetTransfer(1, tr); err != nil {
			t.Fatal(err)
		}
		if err := m.WriteHBA(1, acceptAll, false); err != nil {
			t.Fatal(err)
		}
		if err := m.Reload(ctx, 1); err != nil {
			t.Fatal(err)
		}
	}
	login := func(role, pw string) error {
		cfg, err := pgx.ParseConfig(in.DSN("kingres_transfer_9_aa"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.User, cfg.Password = role, pw
		c, err := pgx.ConnectConfig(ctx, cfg)
		if err == nil {
			_ = c.Close(ctx)
		}
		return err
	}
	if err := login("alice", "pw-alice"); err != nil {
		t.Fatalf("alice before the rule: %v", err)
	}
	apply(instance.TransferRules{Revision: 1, Rules: []instance.TransferRule{instance.RejectTransferRule("kingres_transfer_9_aa", "alice")}})
	var n int
	if err := svc.QueryRow(ctx, `SELECT count(*) FROM pg_hba_file_rules WHERE auth_method = 'reject' AND type IN ('hostssl', 'hostnossl') AND (error IS NULL OR type = 'hostssl') AND user_name = '{+alice}' AND database = '{kingres_transfer_9_aa}'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("pg_hba_file_rules shows %d reject lines of the rule: %v", n, err)
	}
	if err := login("alice", "pw-alice"); err == nil || !strings.Contains(err.Error(), "pg_hba.conf") {
		t.Errorf("alice got in, or the refusal is not the rule: %v", err)
	}
	if err := login("bob", "pw-bob"); err != nil {
		t.Errorf("bob: %v", err)
	}
	if c := in.Connect(t, "kingres_transfer_9_aa"); c == nil {
		t.Error("the service role cannot connect")
	}
	apply(instance.TransferRules{Revision: 2})
	if err := login("alice", "pw-alice"); err != nil {
		t.Errorf("alice after the rule is removed: %v", err)
	}
}

// A closed private database refuses every login but the service role's, on the local socket and over TCP, whatever the network rules of the administrator admit.
func TestClosedRuleOnARealServer(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	m := in.Manager
	svc := in.Connect(t, "postgres")
	for _, q := range []string{
		`CREATE ROLE alice LOGIN PASSWORD 'pw-alice'`, `CREATE ROLE bob LOGIN SUPERUSER PASSWORD 'pw-bob'`, `CREATE DATABASE kingres_transfer_9_aa`,
	} {
		if _, err := svc.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	closed := instance.RejectTransferRule("kingres_transfer_9_aa", "alice")
	closed.Closed = true
	if err := m.SetTransfer(1, instance.TransferRules{Revision: 1, Rules: []instance.TransferRule{closed}}); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteHBA(1, []instance.HBARule{{Type: "host", Databases: []string{"all"}, Users: []string{"all"}, Address: "all", Method: "scram-sha-256"}}, false); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"SELECT count(*) FROM pg_hba_file_rules WHERE error IS NOT NULL AND type IS NULL", "SELECT 2 - count(*) FROM pg_hba_file_rules WHERE database = '{kingres_transfer_9_aa}' AND user_name = '{all}' AND auth_method = 'reject'"} {
		var n int
		if err := svc.QueryRow(ctx, q).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s: %d %v", q, n, err)
		}
	}
	for _, role := range []string{"alice", "bob"} {
		cfg, err := pgx.ParseConfig(in.DSN("kingres_transfer_9_aa"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.User, cfg.Password = role, "pw-"+role
		c, err := pgx.ConnectConfig(ctx, cfg)
		if err == nil {
			_ = c.Close(ctx)
		}
		if err == nil || !strings.Contains(err.Error(), "pg_hba.conf") {
			t.Errorf("%s got in, or the refusal is not the rule: %v", role, err)
		}
	}
	text, err := instance.RenderHBAFull(nil, false, instance.NodeTrust{}, instance.TransferRules{Rules: []instance.TransferRule{closed}})
	if err != nil {
		t.Fatal(err)
	}
	local, peer := strings.Index(text, `local     "kingres_transfer_9_aa" all reject`), strings.Index(text, "local   all  all  peer")
	if local < 0 || peer < 0 || local > peer {
		t.Errorf("the local reject must stand before the sessions of the roles:\n%s", text)
	}
	if c := in.Connect(t, "kingres_transfer_9_aa"); c == nil {
		t.Error("the service role cannot connect")
	}
}
