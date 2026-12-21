// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestEmitMessageSQLByMajor: the four-argument form (with flush) exists from PostgreSQL 17 only; 15 and 16 get the three-argument form (issue 112).
func TestEmitMessageSQLByMajor(t *testing.T) {
	four := "pg_logical_emit_message(false, $1::text, $2::text, true)"
	three := "pg_logical_emit_message(false, $1::text, $2::text)"
	for v, want := range map[string]string{"15.9": three, "15beta1": three, "16.15": three, "16": three, "17.0": four, "17devel": four, "18.7": four, "19.0": four, "": three, "x": three} {
		got := EmitMessageSQL(v)
		if !strings.Contains(got, want) {
			t.Errorf("server_version %q: %s, want %s", v, got, want)
		}
	}
}

// TestCanEmitMessageQueryNamesNoSignature: the query must not pass a signature to has_function_privilege (42883 on a server without that overload).
func TestCanEmitMessageQueryNamesNoSignature(t *testing.T) {
	if strings.Contains(CanEmitMessageQuery, "boolean, text, text, boolean") || !strings.Contains(CanEmitMessageQuery, "COALESCE") {
		t.Errorf("the query depends on one signature: %s", CanEmitMessageQuery)
	}
}

// TestEmitOnTheSourceMajor runs the privilege query and the emit statement on a real source whose DSN is in KINGRES_CDC_SOURCE_DSN (a stock PostgreSQL 15, 16, 17 or 18; the
// role needs no more than a login). Skipped without it.
func TestEmitOnTheSourceMajor(t *testing.T) {
	dsn := os.Getenv("KINGRES_CDC_SOURCE_DSN")
	if dsn == "" {
		t.Skip("KINGRES_CDC_SOURCE_DSN is not set")
	}
	ctx := context.Background()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	var can bool
	if err := c.QueryRow(ctx, CanEmitMessageQuery).Scan(&can); err != nil || !can {
		t.Fatalf("the privilege query: %v %v", can, err)
	}
	lsn, err := PGEmitter{C: c}.Emit(ctx, Mark{})
	if err != nil || lsn == 0 {
		t.Fatalf("emit on server_version %q: %d %v", c.PgConn().ParameterStatus("server_version"), lsn, err)
	}
	t.Logf("server_version %s: emitted at %d", c.PgConn().ParameterStatus("server_version"), lsn)
}
