// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// addRunPolicy inserts a policy row of a table that was bound earlier (the tests of the runs do not need the bind itself).
func addRunPolicy(t *testing.T, admin *pgx.Conn, db, table string, priority int, standbys *bool, binding string) int64 {
	t.Helper()
	var id int64
	if err := admin.QueryRow(context.Background(), `INSERT INTO kingres_cp.warm_policy (database_name, schema_name, table_name, priority, warm_standbys, binding, bound_database_oid, bound_table_oid, bound_relkind, bound_signature, bound_by, created_by, updated_by)
		VALUES ($1, 'public', $2, $3, $4, $5, 1, 2, 'r', 'sig', 'admin', 'admin', 'admin') RETURNING id`, db, table, priority, standbys, binding).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// A cluster of two servers as the inspect answers it: s1 holds the primary of the map group (instance 1) and the standby of group 1 (instance 2), s2
// the primary of group 1 (instance 1). Pools of 2 GiB; the budget of 50 percent is 1 GiB. sizes gives the bytes of a table.
func runCluster(sizes map[string]int64, code map[string]string) func(wire.WarmInspectRequest) []warmup.ServerInspect {
	return func(req wire.WarmInspectRequest) []warmup.ServerInspect {
		mk := func(inst, group int, role string) wire.WarmInstanceInspect {
			in := wire.WarmInstanceInspect{InstanceID: inst, Port: 5400 + inst, Role: role, Group: group,
				Settings: map[string]wire.WarmSetting{"shared_buffers": {Setting: "262144", Unit: "8kB"}, "block_size": {Setting: "8192"}}}
			for _, d := range req.Databases {
				for _, p := range d.Policies {
					st := wire.WarmPolicyState{PolicyID: p.PolicyID, Database: d.Name, State: "ok", Relations: 4, ExpectedBytes: sizes[p.Table], ExpectedExact: req.Exact}
					if c := code[p.Table]; c != "" {
						st.State, st.Code, st.Reason = "failed", c, "the reason of "+c
					}
					in.Policies = append(in.Policies, st)
				}
			}
			return in
		}
		return []warmup.ServerInspect{
			{ServerID: "s1", Instances: []wire.WarmInstanceInspect{mk(1, 0, "primary"), mk(2, 1, "standby")}},
			{ServerID: "s2", Instances: []wire.WarmInstanceInspect{mk(1, 1, "primary")}},
		}
	}
}

func itemsOf(p warmup.PlannedRun) map[string][]int64 {
	out := map[string][]int64{}
	for _, it := range p.Items {
		k := it.ServerID + "/" + string(rune('0'+it.InstanceID))
		for _, x := range it.State.Pending {
			out[k] = append(out[k], x.ID)
		}
		if len(it.State.Pending) == 0 {
			out[k] = nil
		}
	}
	return out
}

// The plan of a run: the policies in order of priority on every instance within the budget, the standby rules, the scope, and every refusal of the start.
func TestPlanARun(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	switchOn(t, core, `{"enabled": true, "manual": {"enabled": true}}`)
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'admin'), ('off', false, 'off', 'admin')`)
	s, _ := core.Reader.Read(ctx)
	mb := int64(1 << 20)
	insp := &fakeInspect{servers: runCluster(map[string]int64{"orders": 300 * mb, "items": 200 * mb, "huge": 4096 * mb, "ad_hoc": 100 * mb, "big_one_off": 2048 * mb}, nil)}
	low := addRunPolicy(t, admin, "shop", "items", 100, nil, "ok")
	high := addRunPolicy(t, admin, "shop", "orders", 500, nil, "ok")
	plan := func(req warmup.RunRequest) (warmup.PlannedRun, error) { return core.PlanRun(ctx, insp, req, s) }

	// Every enabled policy: the higher priority first, on all three instances (a standby too: warmStandbys is on).
	p, err := plan(warmup.RunRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got := itemsOf(p)
	if len(p.Items) != 3 || len(got["s1/1"]) != 2 || got["s1/1"][0] != high || got["s1/1"][1] != low || len(got["s1/2"]) != 2 || len(got["s2/1"]) != 2 {
		t.Fatalf("items %+v", got)
	}
	if it := p.Items[0]; it.State.Port == 0 || it.State.Role == "" || it.State.Pending[0].Table != "orders" || it.State.Pending[0].Database != "shop" || !it.State.Pending[0].Options.Indexes {
		t.Errorf("the item carries what the work needs: %+v", it)
	}
	// A policy of a database that is off is not a target; a policy whose table changed is refused with warmup_no_target.
	offID := addRunPolicy(t, admin, "off", "x", 100, nil, "ok")
	if p2, _ := plan(warmup.RunRequest{}); len(p2.Items) != 3 {
		t.Errorf("a policy of a database that is off is in the run")
	}
	if _, err := plan(warmup.RunRequest{PolicyIDs: []int64{offID}}); asProblem(t, err).Code != problem.WarmupDatabaseOff {
		t.Errorf("a named policy of a database that is off: %v", err)
	}
	gone := addRunPolicy(t, admin, "shop", "gone", 100, nil, "tableMissing")
	if _, err := plan(warmup.RunRequest{PolicyIDs: []int64{gone}}); asProblem(t, err).Code != problem.WarmupNoTarget {
		t.Errorf("a policy with a missing table: %v", err)
	}
	if _, err := plan(warmup.RunRequest{PolicyIDs: []int64{9999}}); asProblem(t, err).Code != problem.NotFound {
		t.Errorf("an unknown policy: %v", err)
	}
	// The scope: a server, and a policy.
	if p, err = plan(warmup.RunRequest{ServerIDs: []string{"s2"}}); err != nil || len(p.Items) != 1 || p.Items[0].ServerID != "s2" {
		t.Fatalf("a server: %v %+v", err, p)
	}
	if p, err = plan(warmup.RunRequest{PolicyIDs: []int64{low}}); err != nil || len(itemsOf(p)["s1/1"]) != 1 {
		t.Fatalf("a policy: %v %+v", err, itemsOf(p))
	}
	if _, err = plan(warmup.RunRequest{ServerIDs: []string{"s9"}}); asProblem(t, err).Code != problem.WarmupNoTarget {
		t.Errorf("a server that is not there: %v", err)
	}

	// The standby rules: the policy's own choice, and a database with the strictest durability (M28).
	exec(t, admin, `UPDATE kingres_cp.warm_policy SET warm_standbys = false WHERE id = $1`, high)
	if p, err = plan(warmup.RunRequest{}); err != nil || len(itemsOf(p)["s1/2"]) != 1 || itemsOf(p)["s1/2"][0] != low {
		t.Fatalf("a policy that is not for standbys: %v %+v", err, itemsOf(p))
	}
	exec(t, admin, `UPDATE kingres_cp.warm_policy SET warm_standbys = NULL WHERE id = $1`, high)
	exec(t, admin, `INSERT INTO kingres_cp.database_setting (database_name, sharding_enabled, durability, ledger_mode, created_by) VALUES ('shop', false, 'syncApply', 'off', 'admin')`)
	if p, err = plan(warmup.RunRequest{}); err != nil || len(p.Items) != 2 {
		t.Fatalf("a syncApply database holds the standbys back: %v %+v", err, itemsOf(p))
	}
	switchOn(t, core, `{"keeper": {"warmSyncApplyStandbys": true}}`)
	s, _ = core.Reader.Read(ctx)
	if p, err = plan(warmup.RunRequest{}); err != nil || len(p.Items) != 3 {
		t.Fatalf("with the setting on: %v %+v", err, itemsOf(p))
	}

	// A policy that is over the budget of an instance is not warmed there (a whole policy is in or out); with nothing left there is no target.
	exec(t, admin, `UPDATE kingres_cp.warm_policy SET table_name = 'huge' WHERE id = $1`, low)
	if p, err = plan(warmup.RunRequest{PolicyIDs: []int64{low}}); !isProblem(err, problem.WarmupNoTarget) {
		t.Fatalf("over the budget: %v %+v", err, p)
	}
	exec(t, admin, `UPDATE kingres_cp.warm_policy SET table_name = 'items' WHERE id = $1`, low)

	// A table without a policy is a one-off: the default options, the lowest priority, after the same checks; it does not fit when the policies and it
	// together are over the budget (the 409 carries the figures).
	if p, err = plan(warmup.RunRequest{Tables: []warmup.RunTable{{Database: "shop", Schema: "public", Table: "ad_hoc"}}}); err != nil {
		t.Fatal(err)
	}
	if x := itemsOf(p)["s2/1"]; len(x) != 1 || x[0] >= 0 {
		t.Fatalf("a one-off table has a negative id: %v", x)
	}
	if p, err = plan(warmup.RunRequest{PolicyIDs: []int64{}, Tables: []warmup.RunTable{{Database: "shop", Schema: "public", Table: "orders"}, {Database: "shop", Schema: "public", Table: "ad_hoc"}}}); err != nil {
		t.Fatal(err)
	}
	if x := itemsOf(p)["s1/1"]; len(x) != 2 || x[0] != high || x[1] >= 0 {
		t.Fatalf("a table with a policy is the policy, and the one-off follows it: %v", x)
	}
	// What the stored policies were seen to need is in warm_observed: 700 MiB of the 1 GiB; the one-off of 2 GiB is refused, with the rows.
	exec(t, admin, `INSERT INTO kingres_cp.warm_observed (policy_id, server_id, instance_id, role, state, expected_bytes) VALUES ($1, 's1', 1, 'primary', 'warm', $2), ($1, 's2', 1, 'primary', 'warm', $2)`, high, 700*mb)
	_, err = plan(warmup.RunRequest{Tables: []warmup.RunTable{{Database: "shop", Schema: "public", Table: "big_one_off"}}})
	if pe := asProblem(t, err); pe.Code != problem.WarmBudgetExceeded || len(pe.Instances.([]warmup.BudgetRow)) != 3 {
		t.Fatalf("a one-off that does not fit: %v", err)
	}
	if _, err = plan(warmup.RunRequest{Tables: []warmup.RunTable{{Database: "shop", Schema: "pg_catalog", Table: "pg_class"}}}); asProblem(t, err).Code != problem.TableNotWarmable {
		t.Errorf("a system table: %v", err)
	}
	if _, err = plan(warmup.RunRequest{Tables: []warmup.RunTable{{Database: "off", Schema: "public", Table: "t"}}}); asProblem(t, err).Code != problem.WarmupDatabaseOff {
		t.Errorf("a one-off table of a database that is off: %v", err)
	}
	if _, err = plan(warmup.RunRequest{Tables: []warmup.RunTable{{Database: "shop"}}}); asProblem(t, err).Code != problem.ValidationFailed {
		t.Errorf("a table without a name: %v", err)
	}

	// The extensions: missing or untrusted is a refusal of the start; a stored policy that cannot be warmed on an instance is a failed part of that
	// instance, not a refusal, and the others of the instance are still planned.
	insp = &fakeInspect{servers: runCluster(map[string]int64{"orders": 300 * mb, "items": 200 * mb}, map[string]string{"orders": "extension_missing"})}
	if _, err = plan(warmup.RunRequest{}); asProblem(t, err).Code != problem.ExtensionMissing {
		t.Errorf("extension missing: %v", err)
	}
	insp = &fakeInspect{servers: runCluster(map[string]int64{"orders": 300 * mb, "items": 200 * mb}, map[string]string{"orders": "extension_untrusted"})}
	if _, err = plan(warmup.RunRequest{}); asProblem(t, err).Code != problem.ExtensionUntrusted {
		t.Errorf("extension untrusted: %v", err)
	}
	insp = &fakeInspect{servers: runCluster(map[string]int64{"orders": 300 * mb, "items": 200 * mb}, map[string]string{"orders": "table_not_warmable"})}
	if p, err = plan(warmup.RunRequest{}); err != nil {
		t.Fatalf("a policy that cannot be warmed on an instance: %v", err)
	}
	if first := p.Items[0].State.Pending[0]; first.ID != high || first.Code != "table_not_warmable" || p.Items[0].State.Pending[1].Code != "" {
		t.Errorf("the failed policy keeps its code and the other is planned: %+v", p.Items[0].State.Pending)
	}
	if _, err = plan(warmup.RunRequest{Tables: []warmup.RunTable{{Database: "shop", Schema: "public", Table: "orders"}}}); err != nil {
		t.Errorf("a table with a policy is not a one-off: %v", err)
	}
	exec(t, admin, `DELETE FROM kingres_cp.warm_policy WHERE id IN ($1, $2)`, high, low)
	if _, err = plan(warmup.RunRequest{}); asProblem(t, err).Code != problem.WarmupNoTarget {
		t.Errorf("nothing to warm: %v", err)
	}
}

func isProblem(err error, code problem.Code) bool {
	p, ok := err.(*problem.Problem)
	return ok && p.Code == code
}

// A fake server for the slices: every instance needs `slices` calls, then answers done; it records what it was asked.
type fakeSlicer struct {
	mu     sync.Mutex
	slices int
	calls  map[string]int
	order  []string // server/instance of each first call, in time order
	stops  []wire.WarmStopRequest
	hook   func(server string, req wire.WarmSliceRequest)
}

func (f *fakeSlicer) Slice(_ context.Context, server string, req wire.WarmSliceRequest) (wire.WarmSliceResponse, error) {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	k := server + "/" + string(rune('0'+req.InstanceID))
	f.calls[k]++
	n := f.calls[k]
	if n == 1 {
		f.order = append(f.order, k)
	}
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		hook(server, req)
	}
	if n < f.slices {
		first := req.Databases[0].Policies[0]
		return wire.WarmSliceResponse{Outcome: "gaveWay", PolicyID: first.PolicyID, Cursor: wire.WarmCursor{PolicyID: first.PolicyID, PlanSignature: "p", Ordinal: n, Block: int64(n) * 100},
			Chunks: 2, BlocksPassed: 200, GaveWayMillis: 500, Relations: 1, Outcomes: []wire.WarmRelationOutcome{{Relation: "public.t_" + first.Table, Kind: "heap", BlocksTotal: 1000, BlocksRead: 100, Millis: 40, Outcome: "gaveWay"}}}, nil
	}
	return wire.WarmSliceResponse{Outcome: "done", Chunks: 1, BlocksPassed: 100, Relations: 2,
		Outcomes: []wire.WarmRelationOutcome{{Relation: "public.t_" + req.Databases[0].Policies[0].Table, Kind: "heap", BlocksTotal: 1000, BlocksRead: 800, Millis: 60, Outcome: "done"}, {Relation: "public.t_idx", Kind: "index", BlocksTotal: 10, BlocksRead: 10, Millis: 5, Outcome: "done"}}}, nil
}

func (f *fakeSlicer) Stop(_ context.Context, _ string, req wire.WarmStopRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, req)
	return nil
}

func startRun(t *testing.T, core *warmup.Core, admin *pgx.Conn, insp *fakeInspect, req warmup.RunRequest) (int64, warmup.PlannedRun) {
	t.Helper()
	ctx := context.Background()
	s, _ := core.Reader.Read(ctx)
	plan, err := core.PlanRun(ctx, insp, req, s)
	if err != nil {
		t.Fatal(err)
	}
	id, err := core.CreateRun(ctx, "ops", plan)
	if err != nil {
		t.Fatal(err)
	}
	return id, plan
}

func newRunWorld(t *testing.T) (*warmup.Core, *pgx.Conn, *fakeInspect) {
	core, admin := pgCore(t)
	switchOn(t, core, `{"enabled": true, "manual": {"enabled": true}}`)
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'admin')`)
	mb := int64(1 << 20)
	addRunPolicy(t, admin, "shop", "orders", 100, nil, "ok")
	return core, admin, &fakeInspect{servers: runCluster(map[string]int64{"orders": 300 * mb}, nil)}
}

// The run's rows: one active run at a time, the items with their stored state, the task, and the removal of a run whose task could not be made.
func TestCreateARunAndItsItems(t *testing.T) {
	core, admin, insp := newRunWorld(t)
	ctx := context.Background()
	id, plan := startRun(t, core, admin, insp, warmup.RunRequest{})
	if len(plan.Items) != 3 {
		t.Fatalf("items %d", len(plan.Items))
	}
	info, err := core.RunInfo(ctx, id)
	if err != nil || info.State != "pending" || info.StartedBy != "ops" || !info.Active() || info.Paused {
		t.Fatalf("info %+v %v", info, err)
	}
	// Another start while this one is active: 409 with the run named; a finished run lets the next one start.
	s, _ := core.Reader.Read(ctx)
	pl, _ := core.PlanRun(ctx, insp, warmup.RunRequest{}, s)
	if _, err := core.CreateRun(ctx, "ops", pl); !isProblem(err, problem.WarmupRunInProgress) || err.(*problem.Problem).Detail == "" {
		t.Fatalf("a second run: %v", err)
	}
	items, err := core.LoadItems(ctx, id)
	if err != nil || len(items) != 3 || items[0].State != "pending" || items[0].Item.Port == 0 || len(items[0].Item.Pending) != 1 {
		t.Fatalf("items %+v %v", items, err)
	}
	if err := core.AttachRunTask(ctx, id, 77); err != nil {
		t.Fatal(err)
	}
	if info, _ = core.RunInfo(ctx, id); info.TaskID == nil || *info.TaskID != 77 {
		t.Errorf("task %+v", info.TaskID)
	}
	if err := core.DeleteRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := core.RunInfo(ctx, id); !isProblem(err, problem.NotFound) {
		t.Errorf("a deleted run: %v", err)
	}
	var n int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.warm_run_item`).Scan(&n); err != nil || n != 0 {
		t.Errorf("the items stay behind: %d %v", n, err)
	}
	id2, _ := startRun(t, core, admin, insp, warmup.RunRequest{})
	if err := core.SetRunState(ctx, id2, "succeeded", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := core.CreateRun(ctx, "ops", pl); err != nil {
		t.Fatalf("after the run finished: %v", err)
	}
}

func supervisorFor(core *warmup.Core, sl *fakeSlicer) *warmup.Supervisor {
	return &warmup.Supervisor{Gate: &warmup.GiveWayer{Core: core}, Slicer: sl}
}

// A run is worked to its end: the slices go on from the cursor, the figures are added up in the items, the totals and the relations, instances are
// taken standbys first, the map group last, and the final state follows from the items.
func TestExecuteARun(t *testing.T) {
	core, admin, insp := newRunWorld(t)
	ctx := context.Background()
	id, _ := startRun(t, core, admin, insp, warmup.RunRequest{})
	sl := &fakeSlicer{slices: 3}
	var seen sync.Map
	sl.hook = func(server string, req wire.WarmSliceRequest) {
		seen.Store(server+"/"+string(rune('0'+req.InstanceID)), req.Token)
		if req.Limits.ReadLimitBytesPerSecond == 0 || req.Databases[0].Policies[0].Table != "orders" {
			t.Errorf("request %+v", req)
		}
	}
	res, err := core.ExecuteRun(ctx, supervisorFor(core, sl), id)
	if err != nil || res.CancelReason != "" {
		t.Fatalf("execute: %v %+v", err, res)
	}
	state, err := core.FinishFromItems(ctx, id)
	if err != nil || state != "succeeded" {
		t.Fatalf("final state %q %v", state, err)
	}
	run, err := core.GetRun(ctx, id)
	if err != nil || run.State != "succeeded" || run.FinishedAt == nil || len(run.Items) != 3 {
		t.Fatalf("run %+v %v", run, err)
	}
	// 3 slices per instance: two of gaveWay (200 blocks, 1 relation, 2 chunks, 0.5 s of bucket) and a done (100 blocks, 2 relations, 1 chunk).
	for _, it := range run.Items {
		if it.State != "succeeded" || it.BlocksRead != 500 || it.Relations != 4 || it.WaitingReason != nil || it.ErrorCode != nil {
			t.Errorf("item %+v", it)
		}
	}
	if run.Totals.BlocksRead != 1500 || run.Totals.Relations != 12 || run.Totals.Chunks != 15 || run.Totals.SecondsGaveWay < 2.9 || run.Totals.SecondsGaveWay > 3.1 {
		t.Errorf("totals %+v", run.Totals)
	}
	// The relations of an instance: the table's relation is one row with the figures of its slices added up, and its last outcome.
	var tbl, idx *warmup.RunRelation
	for i := range *run.Relations {
		r := &(*run.Relations)[i]
		if r.ServerID == "s2" && r.Relation == "public.t_orders" {
			tbl = r
		}
		if r.ServerID == "s2" && r.Relation == "public.t_idx" {
			idx = r
		}
	}
	if tbl == nil || idx == nil || tbl.BlocksRead != 100+100+800 || tbl.Outcome != "done" || tbl.BlocksTotal != 1000 || tbl.Millis != 40+40+60 || idx.Kind != "index" || len(*run.Relations) != 6 {
		t.Errorf("relations %+v", *run.Relations)
	}
	if v, ok := seen.Load("s2/1"); !ok || v != warmup.RunToken(id) {
		t.Errorf("token %v", v)
	}
	// On s1 the standby (instance 2, group 1) was worked before the map group (instance 1).
	var order []string
	for _, k := range sl.order {
		if k == "s1/2" || k == "s1/1" {
			order = append(order, k)
		}
	}
	if len(order) != 2 || order[0] != "s1/2" || order[1] != "s1/1" {
		t.Errorf("the order on a server: %v", sl.order)
	}
	// A repeated step works nothing: every item is finished.
	n := len(sl.calls)
	before := sl.calls["s1/1"]
	if _, err := core.ExecuteRun(ctx, supervisorFor(core, sl), id); err != nil || sl.calls["s1/1"] != before || len(sl.calls) != n {
		t.Errorf("a finished run was worked again: %v", sl.calls)
	}
	_ = admin
}

// The pause of a run: every instance waits at its next slice with the reason runPaused and sends nothing; the resume lets it go on.
func TestAPausedRunWaitsAndResumes(t *testing.T) {
	core, admin, insp := newRunWorld(t)
	ctx := context.Background()
	id, _ := startRun(t, core, admin, insp, warmup.RunRequest{ServerIDs: []string{"s2"}})
	if err := core.PauseRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := core.PauseRun(ctx, id); err != nil {
		t.Fatalf("pausing a paused run: %v", err)
	}
	sl := &fakeSlicer{slices: 1}
	done := make(chan error, 1)
	go func() { _, err := core.ExecuteRun(ctx, supervisorFor(core, sl), id); done <- err }()
	deadline := time.Now().Add(20 * time.Second)
	var reason *string
	for time.Now().Before(deadline) {
		run, err := core.GetRun(ctx, id)
		if err == nil && len(run.Items) == 1 && run.Items[0].WaitingReason != nil {
			reason = run.Items[0].WaitingReason
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if reason == nil || *reason != warmup.ReasonRunPaused {
		t.Fatalf("the waiting reason %v", reason)
	}
	sl.mu.Lock()
	n := len(sl.calls)
	sl.mu.Unlock()
	if n != 0 {
		t.Fatal("a slice was sent while the run was paused")
	}
	if _, err := core.ClearRunPause(ctx, id); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the run did not go on after the resume")
	}
	if st, _ := core.FinishFromItems(ctx, id); st != "succeeded" {
		t.Errorf("state %s", st)
	}
	// A finished run is neither paused nor resumed.
	if err := core.PauseRun(ctx, id); !isProblem(err, problem.WarmupRunFinished) {
		t.Errorf("pause of a finished run: %v", err)
	}
	if _, err := core.ClearRunPause(ctx, id); !isProblem(err, problem.WarmupRunFinished) {
		t.Errorf("resume of a finished run: %v", err)
	}
	if err := core.PauseRun(ctx, 4242); !isProblem(err, problem.NotFound) {
		t.Errorf("an unknown run: %v", err)
	}
}

// A switch that goes off while a run works ends it: the next slice is not sent, the items are canceled and the step reports the reason; pausing all
// warming makes the instances wait and nothing else.
func TestASwitchThatGoesOffEndsTheRun(t *testing.T) {
	core, admin, insp := newRunWorld(t)
	ctx := context.Background()
	id, _ := startRun(t, core, admin, insp, warmup.RunRequest{ServerIDs: []string{"s2"}})
	sl := &fakeSlicer{slices: 5}
	sl.hook = func(string, wire.WarmSliceRequest) {
		sl.mu.Lock()
		n := sl.calls["s2/1"]
		sl.mu.Unlock()
		if n == 2 {
			switchOn(t, core, `{"manual": {"enabled": false}}`)
		}
	}
	res, err := core.ExecuteRun(ctx, supervisorFor(core, sl), id)
	if err != nil || res.CancelReason != warmup.ReasonSwitchedOff {
		t.Fatalf("execute: %v %+v", err, res)
	}
	if sl.calls["s2/1"] != 2 {
		t.Errorf("slices after the switch went off: %d", sl.calls["s2/1"])
	}
	items, _ := core.LoadItems(ctx, id)
	if items[0].State != "canceled" || len(items[0].Item.Pending) != 1 || items[0].Item.Pending[0].Cursor == nil {
		t.Errorf("the item keeps where it stopped: %+v", items[0])
	}
}

// A cancel (the context) interrupts the work: the stop reaches every server of the run, the item is interrupted with its cursor, and a run that is
// executed again goes on from that cursor.
func TestACanceledRunGoesOnFromItsCursor(t *testing.T) {
	core, admin, insp := newRunWorld(t)
	id, _ := startRun(t, core, admin, insp, warmup.RunRequest{ServerIDs: []string{"s2"}})
	sl := &fakeSlicer{slices: 6}
	ctx, cancel := context.WithCancel(context.Background())
	sl.hook = func(string, wire.WarmSliceRequest) {
		sl.mu.Lock()
		n := sl.calls["s2/1"]
		sl.mu.Unlock()
		if n == 3 {
			cancel()
		}
	}
	if _, err := core.ExecuteRun(ctx, supervisorFor(core, sl), id); err != nil {
		t.Fatal(err)
	}
	items, _ := core.LoadItems(context.Background(), id)
	cur := items[0].Item.Pending[0].Cursor
	if items[0].State != "interrupted" || cur == nil || cur.Ordinal != 2 {
		t.Fatalf("the item after a cancel: %+v", items[0])
	}
	sl.mu.Lock()
	stops := len(sl.stops)
	first := sl.stops[0]
	sl.mu.Unlock()
	if stops != 1 || first.Token != warmup.RunToken(id) {
		t.Errorf("stops %+v", sl.stops)
	}
	// Again: the same item, from the cursor (the first request carries it).
	var firstReq wire.WarmSliceRequest
	var once sync.Once
	sl.hook = func(_ string, req wire.WarmSliceRequest) { once.Do(func() { firstReq = req }) }
	if _, err := core.ExecuteRun(context.Background(), supervisorFor(core, sl), id); err != nil {
		t.Fatal(err)
	}
	if firstReq.Cursor == nil || firstReq.Cursor.Ordinal != 2 {
		t.Errorf("the resumed slice does not carry the cursor: %+v", firstReq.Cursor)
	}
	if items, _ = core.LoadItems(context.Background(), id); items[0].State != "succeeded" {
		t.Errorf("after the second execution: %+v", items[0])
	}
}

// The final state of a run follows from its items: failed when every item failed, partial when some did not succeed or a table was skipped for its lock.
func TestTheFinalStateFollowsFromTheItems(t *testing.T) {
	for _, tc := range []struct {
		name  string
		items []string // the states of the items
		locks int
		want  string
	}{
		{"all succeeded", []string{"succeeded", "succeeded"}, 0, "succeeded"},
		{"one failed", []string{"succeeded", "failed"}, 0, "partial"},
		{"all failed", []string{"failed", "failed"}, 0, "failed"},
		{"one skipped", []string{"succeeded", "skipped"}, 0, "partial"},
		{"a table skipped for its lock", []string{"succeeded", "succeeded"}, 1, "partial"},
		{"one interrupted", []string{"succeeded", "interrupted"}, 0, "partial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core, admin := pgCore(t)
			ctx := context.Background()
			exec(t, admin, `INSERT INTO kingres_cp.warm_run (scope, state, started_by) VALUES ('{}', 'running', 'ops')`)
			var id int64
			if err := admin.QueryRow(ctx, `SELECT max(id) FROM kingres_cp.warm_run`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			for i, st := range tc.items {
				exec(t, admin, `INSERT INTO kingres_cp.warm_run_item (run_id, server_id, instance_id, state, skipped_locked) VALUES ($1, 's1', $2, $3, $4)`, id, i+1, st, map[bool]int{true: tc.locks}[i == 0])
			}
			got, err := core.FinishFromItems(ctx, id)
			if err != nil || got != tc.want {
				t.Errorf("%s: %q %v", tc.name, got, err)
			}
		})
	}
}

// The pause of a run lasts at most limits.maxPauseMinutes; a run that was paused for longer is found; the claim of the poll loop is a pause with a
// reason that interrupts the items that ran.
func TestPausedTooLongAndClaimedByTheLoop(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	exec(t, admin, `INSERT INTO kingres_cp.warm_run (scope, state, started_by, paused, paused_at) VALUES ('{}', 'running', 'ops', true, now() - interval '5 hours'), ('{}', 'running', 'ops', true, now() - interval '1 hour'), ('{}', 'running', 'ops', false, NULL)`)
	late, err := core.PausedTooLong(ctx, 4*time.Hour)
	if err != nil || len(late) != 1 || late[0].ID == 0 {
		t.Fatalf("late %+v %v", late, err)
	}
	var id int64
	if err := admin.QueryRow(ctx, `SELECT id FROM kingres_cp.warm_run WHERE NOT paused`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	exec(t, admin, `INSERT INTO kingres_cp.warm_run_item (run_id, server_id, instance_id, state) VALUES ($1, 's1', 1, 'running'), ($1, 's1', 2, 'succeeded'), ($1, 's2', 1, 'pending')`, id)
	if err := core.MarkClaimedByLoop(ctx, id); err != nil {
		t.Fatal(err)
	}
	info, _ := core.RunInfo(ctx, id)
	if info.State != "paused" || !info.Paused || info.PauseReason == nil || *info.PauseReason != warmup.PauseClaimedByLoop || info.PausedAt == nil {
		t.Fatalf("the run: %+v", info)
	}
	items, _ := core.LoadItems(ctx, id)
	if items[0].State != "interrupted" || items[1].State != "succeeded" || items[2].State != "pending" {
		t.Errorf("items %+v", items)
	}
	// The resume sets it running again and says why it was paused.
	was, err := core.ClearRunPause(ctx, id)
	if err != nil || was.PauseReason == nil || *was.PauseReason != warmup.PauseClaimedByLoop {
		t.Fatalf("resume: %+v %v", was, err)
	}
	if info, _ = core.RunInfo(ctx, id); info.State != "running" || info.Paused || info.PauseReason != nil {
		t.Errorf("after the resume: %+v", info)
	}
	// The retention.
	exec(t, admin, `UPDATE kingres_cp.warm_run SET state = 'succeeded', finished_at = now() - interval '20 days' WHERE id = $1`, id)
	if n, err := core.PruneRuns(ctx, 14); err != nil || n != 1 {
		t.Errorf("prune: %d %v", n, err)
	}
}
