// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterhooks

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The restored system database gets the network rules that were in force before the restore, so that what writes the stored rules to a server writes those.
func TestTheRestoredSystemDatabaseGetsTheNetworkRulesInForce(t *testing.T) {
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
	// as of the restore point: a rule that was removed since
	exec(t, sys, `INSERT INTO kingres_cp.network_rule (revision, position, rule) VALUES (2, 0, '{"type": "host", "method": "trust"}')`)
	exec(t, sys, `INSERT INTO kingres_cp.network_revision (revision, updated_by) VALUES (2, 'old')`)
	now := &restorestate.NetworkSnapshot{Revision: 5, TLSRequired: true, UpdatedBy: "alice", Rules: []json.RawMessage{json.RawMessage(`{"type": "host", "method": "reject"}`)}}
	for range 2 {
		if _, err := Reconcile(ctx, sys, ReconcileInput{Network: now}); err != nil {
			t.Fatal(err)
		}
		got, err := catalog.NetworkInForce(ctx, sys)
		if err != nil || !reflect.DeepEqual(got, now) {
			t.Fatalf("%+v %v", got, err)
		}
	}
}
