// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package rebalance

import (
	"context"
	"testing"
)

// A rebalance plans each database on its own over the servers (owner decision of 2026-12-21, issue 110): the call of
// plan_rebalance for a database carries no extra_load, whatever the other databases of the run hold. The stand-in of the
// extension records the argument it receives.
func TestEachDatabaseIsPlannedWithoutTheLoadOfTheOthers(t *testing.T) {
	e, _ := newGuardEnv(t)
	stub := schemaStub(t, e)
	ctx := context.Background()
	for _, q := range []string{
		`CREATE OR REPLACE FUNCTION kingres.plan_rebalance(strategy text, threshold float8, max_moves int, drain_only bool, extra_load jsonb, exclude_groups int[], colocation_ids int[])
		   RETURNS TABLE (seq int, colocation_id int, bucket int, source_group int, target_group int, cost bigint, size_bytes bigint, reason text) LANGUAGE sql AS $$
		   INSERT INTO kingres.call_log VALUES ('plan_rebalance', coalesce(extra_load::text, 'NULL'), 0);
		   SELECT 1, 1, 0, 1, 2, 1::bigint, NULL::bigint, 'balance'::text $$`,
	} {
		if _, err := stub.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	b := &PG{Conns: e}
	moves, err := b.Plan(ctx, []string{"a", "b"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(moves) != 2 || moves[0].Database != "a" || moves[1].Database != "b" {
		t.Fatalf("each database is planned: %+v", moves)
	}
	var calls, withExtra int
	if err := stub.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE arg <> 'NULL') FROM kingres.call_log WHERE fn = 'plan_rebalance'`).Scan(&calls, &withExtra); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || withExtra != 0 {
		t.Errorf("plan_rebalance calls = %d, with an extra_load = %d; want 2 and 0", calls, withExtra)
	}
}
