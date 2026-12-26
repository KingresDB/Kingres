// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The defect of the failover trial (old primary back at another address): a member connects as the service role without a password; where no certificate rule of the
// primary matches its address and a password rule does, a real server answers "password authentication failed". The advice must point to the address.
func TestAMemberWithoutACertificateRuleIsAskedForAPasswordAndToldAboutTheAddress(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	// No node trust: the loopback address of the client is like a new address, and the fixed password rules of the service role answer it.
	in := pgtest.Start(t, []instance.HBARule{})
	cfg, err := pgx.ParseConfig(in.DSN("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Password, cfg.Host = instance.ServiceRole, "", "127.0.0.1"
	c, err := pgx.ConnectConfig(context.Background(), cfg)
	if err == nil {
		_ = c.Close(context.Background())
		t.Fatal("a connection without a password must be refused")
	}
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "28P01" {
		t.Fatalf("expected 28P01 from the server, got %v", err)
	}
	got := connectError(Entry{Group: 1, PrimaryServer: "node-c"}, err)
	for _, want := range []string{"password authentication failed", "signs in with its certificate", "peer-address-refresh"} {
		if !strings.Contains(got.Error(), want) {
			t.Errorf("message lacks %q: %v", want, got)
		}
	}
}
