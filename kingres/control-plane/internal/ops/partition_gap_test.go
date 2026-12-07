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

func TestFirstGapOnlyFarSpans(t *testing.T) {
	// nothing before the first span counts, and a table whose only span lies beyond the horizon has no gap
	if _, ok := firstGap([]span{{ts(20), ts(25)}}, ts(1), ts(10)); ok {
		t.Error("one span is not a hole")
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
	list := func() string {
		return scalar(t, c, `SELECT string_agg(relname, ',' ORDER BY relname) FROM pg_inherits i JOIN pg_class x ON x.oid = i.inhrelid WHERE i.inhparent = 'public.rl'::regclass`)
	}
	before := list()
	on, off := true, false
	tehran := api.PartitionPolicyRequest{PartitionEvery: "P1M", CreateAhead: "P2M", Timezone: "Asia/Tehran", Enabled: &on}
	utc := api.PartitionPolicyRequest{PartitionEvery: "P1M", CreateAhead: "P2M", Timezone: "UTC", Enabled: &on}

	// switched on, the policy is refused, and the refusal leaves no policy
	_, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "rl", tehran)
	p := wantCode(t, err, problem.PartitionPolicyConflict)
	if !strings.Contains(p.Detail, "no partition for") || !strings.Contains(p.Detail, "rl_prev") {
		t.Errorf("the refusal does not name the range and the partitions: %q", p.Detail)
	}
	if n := scalar(t, c, `SELECT count(*) FROM kingres.timepart_policy WHERE table_name = 'rl'`); n != "0" {
		t.Errorf("a refused put left %s policies", n)
	}
	// switched off, it is accepted: a table is repaired with a policy in place
	tehran.Enabled = &off
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "rl", tehran); err != nil {
		t.Fatalf("a policy that is off: %v", err)
	}
	// the plan, the health and the run of the stored policy
	// (with the extension that has the rule in SQL the plan is not refused: it shows the range that the policy would leave bare as a row of kind gap)
	gapPlan, err := o.PlanPartitionPolicy(ctx, "postgres", "public", "rl", api.PlanPartitionPolicyRequest{})
	if err != nil {
		t.Fatalf("the plan of the stored policy: %v", err)
	}
	if n := gapRows(gapPlan); n != 1 {
		t.Errorf("the plan has %d rows of kind gap, want 1: %+v", n, gapPlan.Actions)
	}
	pol, err := o.GetPartitionPolicy(ctx, "postgres", "public", "rl")
	if err != nil || pol.Health.PartitionsAhead == nil {
		t.Fatalf("policy %+v %v", pol, err)
	}
	// the count ends where the unbroken run of partitions ends (the end of this month), not at rl_far
	if scalar(t, c, `SELECT abs(extract(epoch FROM ('`+*pol.Health.PartitionsAhead+`'::interval
		- (date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' + interval '1 month' - now())))) < 120`) != "true" {
		t.Errorf("partitionsAhead %s is not the time to the end of this month", *pol.Health.PartitionsAhead)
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
	if after := list(); after != before {
		t.Errorf("the run created partitions: %s, before %s", after, before)
	}
	if st := scalar(t, c, `SELECT state FROM kingres.timepart_run WHERE table_name = 'rl' ORDER BY run_id DESC LIMIT 1`); st != "failed" {
		t.Errorf("run state %s", st)
	}
	// switching it on is checked again
	tehran.Enabled = &on
	_, err = o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "rl", tehran)
	wantCode(t, err, problem.PartitionPolicyConflict)
	// the UTC grid matches the bounds; a plan with the policy of the request is refused the same way
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "rl", utc); err != nil {
		t.Fatalf("UTC: %v", err)
	}
	if _, err := o.PlanPartitionPolicy(ctx, "postgres", "public", "rl", api.PlanPartitionPolicyRequest{}); err != nil {
		t.Fatalf("plan of the UTC policy: %v", err)
	}
	// ... and a plan with the policy of the request shows the same range as a row of kind gap
	reqPlan, err := o.PlanPartitionPolicy(ctx, "postgres", "public", "rl", api.PlanPartitionPolicyRequest{Policy: &tehran})
	if err != nil {
		t.Fatalf("the plan of the policy of the request: %v", err)
	}
	if n := gapRows(reqPlan); n != 1 {
		t.Errorf("the plan of the policy of the request has %d rows of kind gap, want 1: %+v", n, reqPlan.Actions)
	}
}

// gapRows counts the rows of kind gap of a plan.
func gapRows(p api.PartitionPlan) int {
	n := 0
	for _, a := range p.Actions {
		if a.Kind == "gap" {
			n++
		}
	}
	return n
}

// Tables that the check must not refuse: no partition at all, a hand-made partition wider than a cell on the grid, only a partition far ahead, and a key
// without a time zone (its grid is in UTC whatever the zone of the policy says).
func TestIntegrationPolicyOnTablesWithoutAGapIsAccepted(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	mk := func(name, keytype string) {
		execAll(t, c, `CREATE TABLE public.`+name+` (id bigserial, created_at `+keytype+` NOT NULL, PRIMARY KEY (id, created_at)) PARTITION BY RANGE (created_at)`)
	}
	part := func(name, child, from, to string) {
		execAll(t, c, `DO $$ DECLARE m timestamp := date_trunc('month', now() AT TIME ZONE 'UTC'); BEGIN
		   EXECUTE format('CREATE TABLE public.`+child+` PARTITION OF public.`+name+` FOR VALUES FROM (%L) TO (%L)', `+from+`, `+to+`);
		 END $$`)
	}
	mk("ge_empty", "timestamptz")
	mk("ge_wide", "timestamptz")
	part("ge_wide", "ge_wide_p", "m - interval '1 month'", "m + interval '3 months'")
	mk("ge_far", "timestamptz")
	part("ge_far", "ge_far_p", "m + interval '9 months'", "m + interval '10 months'")
	mk("ge_naive", "timestamp")
	part("ge_naive", "ge_naive_prev", "m - interval '1 month'", "m")
	part("ge_naive", "ge_naive_cur", "m", "m + interval '1 month'")
	for _, tc := range []struct{ table, tz string }{
		{"ge_empty", "Asia/Tehran"}, {"ge_wide", "UTC"}, {"ge_far", "Asia/Tehran"}, {"ge_naive", "Asia/Tehran"},
	} {
		req := api.PartitionPolicyRequest{PartitionEvery: "P1M", CreateAhead: "P2M", Timezone: tc.tz}
		if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", tc.table, req); err != nil {
			t.Errorf("%s: put: %v", tc.table, err)
			continue
		}
		if _, err := o.PlanPartitionPolicy(ctx, "postgres", "public", tc.table, api.PlanPartitionPolicyRequest{}); err != nil {
			t.Errorf("%s: plan: %v", tc.table, err)
		}
		if pol, err := o.GetPartitionPolicy(ctx, "postgres", "public", tc.table); err != nil || pol.Health.PartitionsAhead == nil {
			t.Errorf("%s: get: %+v %v", tc.table, pol, err)
		}
	}
}
