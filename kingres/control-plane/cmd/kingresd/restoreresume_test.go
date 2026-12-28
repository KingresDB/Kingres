// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The local resume makes the paused task of the named restore pending, and no other.
func TestResumeRestoreTask(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	add := func(state string, restore int) (id int64) {
		if err := sys.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, progress, created_by)
			VALUES ('backup.restore.cluster', $1, 'cluster', 'backup-restore', jsonb_build_object('restoreId', $2::int), '{}', 'test') RETURNING id`, state, restore).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	done := add("done", 2)
	paused := add("paused", 3)
	if _, err := resumeRestoreTask(ctx, sys, 2, "x"); err == nil {
		t.Fatal("a restore with no paused task was resumed")
	}
	got, err := resumeRestoreTask(ctx, sys, 3, "why")
	if err != nil || got != paused {
		t.Fatalf("%d %v", got, err)
	}
	var state, detail, other string
	if err := sys.QueryRow(ctx, `SELECT state, progress->>'detail', (SELECT state FROM kingres_cp.task WHERE id = $2) FROM kingres_cp.task WHERE id = $1`, paused, done).Scan(&state, &detail, &other); err != nil {
		t.Fatal(err)
	}
	if state != "pending" || detail != "why" || other != "done" {
		t.Fatalf("%s %s %s", state, detail, other)
	}
}
