// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

func ts(d int) time.Time { return time.Date(2026, 1, d, 0, 0, 0, 0, time.UTC) }

func TestFirstGap(t *testing.T) {
	// the table of issue 55: [1,10) and [10,20) exist, the cell [19,29) is left out because it overlaps, [29,39) is created
	have := []span{{ts(1), ts(10)}, {ts(10), ts(20)}}
	made := []span{{ts(29), ts(31)}}
	g, ok := firstGap(append(have, made...), ts(5), ts(40))
	if !ok || !g.Lo.Equal(ts(20)) || !g.Hi.Equal(ts(29)) {
		t.Fatalf("gap %v %v", g, ok)
	}
	// a hole that ends before the time asked from is history, not a problem
	// a hole that starts at or after the horizon is the work of a later run
	if _, ok := firstGap(append(have, made...), ts(5), ts(20)); ok {
		t.Error("a hole beyond the horizon is not a gap")
	}
	if _, ok := firstGap(append(have, made...), ts(30), ts(40)); ok {
		t.Error("a hole in the past is not a gap ahead")
	}
	// no hole: touching spans, in any order, and spans that nest
	if _, ok := firstGap([]span{{ts(10), ts(20)}, {ts(1), ts(10)}, {ts(5), ts(7)}, {ts(20), ts(25)}}, ts(1), ts(40)); ok {
		t.Error("contiguous spans have no gap")
	}
	if _, ok := firstGap(nil, ts(1), ts(2)); ok {
		t.Error("no spans, no gap")
	}
}

func TestCoveredUntil(t *testing.T) {
	s := []span{{ts(1), ts(10)}, {ts(10), ts(20)}, {ts(25), ts(30)}}
	if e, ok := coveredUntil(s, ts(5)); !ok || !e.Equal(ts(20)) {
		t.Errorf("until %v %v", e, ok)
	}
	if e, ok := coveredUntil(s, ts(26)); !ok || !e.Equal(ts(30)) {
		t.Errorf("until %v %v", e, ok)
	}
	if _, ok := coveredUntil(s, ts(22)); ok {
		t.Error("22 is in the hole")
	}
	if _, ok := coveredUntil(s, ts(30)); ok {
		t.Error("the upper bound is not held")
	}
}

// The policy of issue 55: partitions with UTC month bounds under a policy in Asia/Tehran. The cell of the policy that starts on 31 December 20:30 UTC overlaps
// the partition of December without covering January, so the run used to create the cell after it and leave January with no partition.
func TestIntegrationPolicyThatLeavesAGapIsRefused(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	execAll(t, c,
		`CREATE TABLE public.rl (id bigserial, created_at timestamptz NOT NULL, body text, PRIMARY KEY (id, created_at)) PARTITION BY RANGE (created_at)`,
		`DO $$ DECLARE m timestamptz := date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'; BEGIN
		   EXECUTE format('CREATE TABLE public.rl_prev PARTITION OF public.rl FOR VALUES FROM (%L) TO (%L)', m - interval '1 month', m);
		   EXECUTE format('CREATE TABLE public.rl_cur PARTITION OF public.rl FOR VALUES FROM (%L) TO (%L)', m, m + interval '1 month');
		   EXECUTE format('CREATE TABLE public.rl_far PARTITION OF public.rl FOR VALUES FROM (%L) TO (%L)', m + interval '5 months', m + interval '6 months');
		 END $$`)
	before := scalar(t, c, `SELECT string_agg(relname, ',' ORDER BY relname) FROM pg_inherits i JOIN pg_class x ON x.oid = i.inhrelid WHERE i.inhparent = 'public.rl'::regclass`)
	tehran := api.PartitionPolicyRequest{PartitionEvery: "P1M", CreateAhead: "P2M", Timezone: "Asia/Tehran"}
	utc := api.PartitionPolicyRequest{PartitionEvery: "P1M", CreateAhead: "P2M", Timezone: "UTC"}
	disabled := false
	tehran.Enabled, utc.Enabled = &disabled, &disabled

	// the put is refused and leaves no policy
	_, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "rl", tehran)
	p := wantCode(t, err, problem.PartitionPolicyConflict)
	if !strings.Contains(p.Detail, "no partition for") || !strings.Contains(p.Detail, "rl_prev") {
		t.Errorf("the refusal does not name the range and the partitions: %q", p.Detail)
	}
	if n := scalar(t, c, `SELECT count(*) FROM kingres.timepart_policy WHERE table_name = 'rl'`); n != "0" {
		t.Errorf("a refused put left %s policies", n)
	}
	// the UTC grid matches the bounds
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "rl", utc); err != nil {
		t.Fatalf("UTC: %v", err)
	}
	if _, err := o.PlanPartitionPolicy(ctx, "postgres", "public", "rl", api.PlanPartitionPolicyRequest{}); err != nil {
		t.Fatalf("plan of the UTC policy: %v", err)
	}
	// a plan with the policy of the request is refused the same way
	_, err = o.PlanPartitionPolicy(ctx, "postgres", "public", "rl", api.PlanPartitionPolicyRequest{Policy: &tehran})
	wantCode(t, err, problem.PartitionPolicyConflict)

	// a policy that was stored before the check existed (here written in SQL): the plan, the health and the run
	execAll(t, c, `SELECT kingres.timepart_set_policy('public.rl'::regclass, interval '1 month', interval '2 months', NULL, 'drop', NULL, NULL, NULL, 'Asia/Tehran', interval '1 hour', false)`)
	_, err = o.PlanPartitionPolicy(ctx, "postgres", "public", "rl", api.PlanPartitionPolicyRequest{})
	wantCode(t, err, problem.PartitionPolicyConflict)
	pol, err := o.GetPartitionPolicy(ctx, "postgres", "public", "rl")
	if err != nil || pol.Health.PartitionsAhead == nil {
		t.Fatalf("policy %+v %v", pol, err)
	}
	// the partition far ahead does not count: the count ends at the end of the current month
	if scalar(t, c, `SELECT '`+*pol.Health.PartitionsAhead+`'::interval > interval '32 days'`) != "false" {
		t.Errorf("partitionsAhead %s counts the partitions after the hole", *pol.Health.PartitionsAhead)
	}
	at := time.Now()
	in, err := o.PrepareMaintain(ctx, "admin", "postgres", "public", "rl", &at, "manual")
	if err != nil {
		t.Fatal(err)
	}
	tk, err := o.StartTask(ctx, KindMaintain, "table", "postgres/public.rl", in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	o.Wait()
	got, err := o.Engine().Get(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != task.Failed {
		t.Fatalf("the run of a policy that leaves a gap ended %s", got.State)
	}
	if after := scalar(t, c, `SELECT string_agg(relname, ',' ORDER BY relname) FROM pg_inherits i JOIN pg_class x ON x.oid = i.inhrelid WHERE i.inhparent = 'public.rl'::regclass`); after != before {
		t.Errorf("the run created partitions: %s, before %s", after, before)
	}
	if st := scalar(t, c, `SELECT state FROM kingres.timepart_run WHERE table_name = 'rl' ORDER BY run_id DESC LIMIT 1`); st != "failed" {
		t.Errorf("run state %s", st)
	}
}
