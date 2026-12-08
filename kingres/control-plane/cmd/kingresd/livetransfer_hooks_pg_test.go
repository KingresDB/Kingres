// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// TestTheCutsAreKeptInTheProgressOfTheRecord runs SaveCuts and LoadCuts against the migration: the positions survive a round trip through the jsonb
// column, a second save replaces the first, and the other members of the progress are kept. Needs a PostgreSQL instance (the record has no
// mode, as a push needs a connection that this record does not have).
func TestTheCutsAreKeptInTheProgressOfTheRecord(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE "+sysdb.Database); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := conn.QueryRow(ctx, `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, name_hex, cluster_id, options, progress, created_by, created_by_oid)
		VALUES ('out', 'shop', 'streaming', '0123abcd', 'c1', '{}', '{"rows": 5}', 'alice', 16401) RETURNING transfer_id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	h := liveHooks{records: livetransfer.Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if err := f(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}}}
	if _, err := h.LoadCuts(ctx, id); err == nil {
		t.Error("a transfer that has no cut must say so")
	}
	if err := h.SaveCuts(ctx, id, map[int]livetransfer.LSN{0: 100, 3: 0x1_0000_002A}); err != nil {
		t.Fatal(err)
	}
	got, err := h.LoadCuts(ctx, id)
	if err != nil || len(got) != 2 || got[0] != 100 || got[3] != 0x1_0000_002A {
		t.Fatalf("%v %v", got, err)
	}
	if err := h.SaveCuts(ctx, id, map[int]livetransfer.LSN{0: 200}); err != nil {
		t.Fatal(err)
	}
	if got, _ = h.LoadCuts(ctx, id); len(got) != 1 || got[0] != 200 {
		t.Errorf("the second cut did not replace the first: %v", got)
	}
	var rows int
	if err := conn.QueryRow(ctx, `SELECT (progress ->> 'rows')::int FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&rows); err != nil || rows != 5 {
		t.Errorf("the other members of the progress must stay: %d %v", rows, err)
	}
}
