// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterhooks

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The restored system database gets the network rules that were in force before the restore, so that what writes the stored rules to a server writes those. The
// revision of the restored one says nothing: the clusters that were restored before can have the same number with other rules.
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
	exec(t, sys, `INSERT INTO kingres_cp.network_revision (revision, updated_by) VALUES (1, 'old')`)
	rule := func(method string) []json.RawMessage {
		return []json.RawMessage{json.RawMessage(`{"type":"host","method":"` + method + `"}`)}
	}
	for _, c := range []struct {
		name              string
		restored, inForce int64
		same              bool
		want              int64
	}{
		{"a lower revision", 2, 5, false, 5},
		{"the same revision with other rules", 5, 5, false, 6},
		{"a higher revision with other rules", 7, 5, false, 8},
		{"the same rules under another revision", 7, 5, true, 7},
	} {
		// as of the restore point: a rule that was removed since, or the one in force
		method := "trust"
		if c.same {
			method = "reject"
		}
		exec(t, sys, `DELETE FROM kingres_cp.network_rule`)
		exec(t, sys, `INSERT INTO kingres_cp.network_rule (revision, position, rule) VALUES (`+strconv.FormatInt(c.restored, 10)+`, 0, '{"method": "`+method+`", "type": "host"}')`)
		exec(t, sys, `UPDATE kingres_cp.network_revision SET revision = `+strconv.FormatInt(c.restored, 10)+`, tls_required = true`)
		now := &restorestate.NetworkSnapshot{Revision: c.inForce, TLSRequired: true, UpdatedBy: "alice", Rules: rule("reject")}
		for range 2 {
			if _, err := Reconcile(ctx, sys, ReconcileInput{Network: now}); err != nil {
				t.Fatal(err)
			}
			got, err := catalog.NetworkInForce(ctx, sys)
			if err != nil || got.Revision != c.want || !got.TLSRequired || !sameRules(got.Rules, now.Rules) {
				t.Fatalf("%s: %+v %v", c.name, got, err)
			}
		}
	}
}
