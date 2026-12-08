// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// A table with a DEFAULT partition has a policy (issue 58): the put is accepted, the policy and the plan show the state of the default, a run creates the
// ranges before the one that the default blocks, fails that one, skips the ones after it and ends partial, and the health names the problem. The test needs
// the extension of the installation to be the version that has the default partition (the one after 0.4); with an older one it is skipped.
func TestIntegrationPartitionPolicyDefaultPartition(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	// a read never installs the extension (the policy put does): install it before the test asks whether it has the gate
	if err := o.ensureExtensions(ctx, "postgres", []string{ExtTimepart}, false); err != nil {
		t.Fatal(err)
	}
	if scalar(t, c, `to_regprocedure('kingres.timepart__default_state(oid,text,text,boolean)') IS NOT NULL`) != "true" {
		t.Skip("the kingres_timepart of this installation has no default-partition gate (an older version)")
	}
	execAll(t, c,
		`ALTER DATABASE postgres SET kingres_timepart.default_scan_max_mb = 1`,
		`CREATE TABLE public.evd (ts timestamptz NOT NULL, n int) PARTITION BY RANGE (ts)`,
		`CREATE TABLE public.evd_default PARTITION OF public.evd DEFAULT`)
	// the range of Jan 12 holds a row of the default: it and the ranges after it are blocked
	execAll(t, c, `INSERT INTO public.evd VALUES ('2026-01-12 05:00:00+00', 1)`)
	pol := api.PartitionPolicyRequest{PartitionEvery: "P1D", CreateAhead: "P3D", RetentionAction: "drop"}
	got, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "evd", pol)
	if err != nil {
		t.Fatalf("a table with a default partition is accepted: %v", err)
	}
	if got.DefaultPartition == nil || got.DefaultPartition.Name != "evd_default" {
		t.Fatalf("defaultPartition %+v", got.DefaultPartition)
	}
	at := asOf.Add(5 * time.Hour) // not on the grid: the cell that starts at the horizon is then within it, and is the one that the run skips
	plan, err := o.PlanPartitionPolicy(ctx, "postgres", "public", "evd", api.PlanPartitionPolicyRequest{AsOf: &at})
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, a := range plan.Actions {
		if a.Kind == "create" && a.DefaultPartition != nil {
			states[a.Partition] = a.DefaultPartition.State
		}
	}
	if states["evd_p20260112"] != "hasRows" || states["evd_p20260110"] != "clear" {
		t.Errorf("the plan says %v", states)
	}
	// a run
	in, err := o.PrepareMaintain(ctx, "admin", "postgres", "public", "evd", &at, "manual")
	if err != nil {
		t.Fatal(err)
	}
	tk, err := o.StartTask(ctx, KindMaintain, "table", "postgres/public.evd", in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	o.Wait()
	if _, err := o.Engine().Get(ctx, tk.ID); err != nil {
		t.Fatal(err)
	}
	if n := scalar(t, c, `SELECT string_agg(a.partition_name || ':' || a.state, ',' ORDER BY a.seq) FROM kingres.timepart_run_action a
		WHERE a.run_id = (SELECT max(run_id) FROM kingres.timepart_run WHERE table_name = 'evd') AND a.kind = 'create'`); !strings.HasPrefix(n, "evd_p20260110:done,evd_p20260111:done,evd_p20260112:failed") ||
		!strings.Contains(n, "evd_p20260113:skipped") {
		t.Errorf("the actions of the run: %s", n)
	}
	if s := scalar(t, c, `SELECT state FROM kingres.timepart_run WHERE table_name = 'evd' ORDER BY run_id DESC LIMIT 1`); s != "partial" {
		t.Errorf("the run is %s", s)
	}
	if d := scalar(t, c, `SELECT count(*) FROM public.evd_default`); d != "1" {
		t.Errorf("the default holds %s rows: nothing may be moved or deleted", d)
	}
	pg, err := o.GetPartitionPolicy(ctx, "postgres", "public", "evd")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(pg.Health.Problems, ","), "defaultPartitionHasRows") || pg.Health.OK {
		t.Errorf("health %+v", pg.Health)
	}
}
