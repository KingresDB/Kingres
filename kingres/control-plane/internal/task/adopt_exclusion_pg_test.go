// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Migration 0990 (placeholder number): the trigger of the system database gives the answers of the in-process store (the same cases).
func TestTheSystemDatabaseExcludesAdoptionAsTheMemStoreDoes(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	adoptExclusionCases(t, task.NewPGStore(conn), func(state, target string) {
		var err error
		if state == "mixed" {
			_, err = conn.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'mixed', target = $1, started_at = now()`, target)
		} else {
			_, err = conn.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'none', target = NULL, started_at = NULL`)
		}
		if err != nil {
			t.Fatal(err)
		}
	})
}
