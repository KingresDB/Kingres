// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup_test

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

const gib = int64(1) << 30

func fig(server string, inst int, sb int64, pct int) warmup.InstanceFigures {
	return warmup.InstanceFigures{ServerID: server, InstanceID: inst, Role: "primary", SharedBuffersBytes: sb, BudgetPercent: pct}
}

func ptr(n int64) *int64 { return &n }

// Rule 7: the demand of the other policies plus the size of the new one is compared with floor(shared_buffers x percent / 100) on every instance;
// the figures of every instance are returned, the worst first; a replace that makes no bigger demand is not refused for an instance that is over budget
// for other reasons.
func TestEvaluateTheBudget(t *testing.T) {
	a, b, c := warmup.Key{ServerID: "s1", InstanceID: 1}, warmup.Key{ServerID: "s1", InstanceID: 2}, warmup.Key{ServerID: "s2", InstanceID: 1}
	insts := []warmup.InstanceFigures{fig("s1", 1, 16*gib, 50), fig("s1", 2, 8*gib, 50), fig("s2", 1, 16*gib, 25)}
	// budgets: 8 GiB, 4 GiB, 4 GiB
	others := map[warmup.Key]int64{a: 2 * gib, b: 0, c: 0}
	rows, refused := warmup.Evaluate(insts, others, nil, map[warmup.Key]int64{a: 6 * gib, b: 4 * gib, c: 4 * gib})
	if refused {
		t.Errorf("exactly at the budget is accepted: %+v", rows)
	}
	rows, refused = warmup.Evaluate(insts, others, nil, map[warmup.Key]int64{a: 6*gib + 1, b: 5 * gib, c: 4 * gib})
	if !refused || len(rows) != 3 {
		t.Fatalf("over the budget: %+v", rows)
	}
	// worst first: b is over by 1 GiB, a by 1 byte, c fits
	if rows[0].InstanceID != 2 || *rows[0].OverByBytes != gib || rows[1].ServerID != "s1" || rows[1].InstanceID != 1 || *rows[1].OverByBytes != 1 || rows[2].OverByBytes != nil {
		t.Errorf("order: %+v", rows)
	}
	if rows[0].BudgetBytes != 4*gib || rows[0].DemandBytes != 0 || rows[0].WithPolicyBytes != 5*gib || rows[0].SharedBuffersBytes != 8*gib || rows[2].BudgetBytes != 4*gib {
		t.Errorf("figures: %+v", rows)
	}
	// A replace that only changes options: the instance is over budget because of the others, but the demand does not grow: not refused.
	over := map[warmup.Key]int64{a: 9 * gib}
	old := map[warmup.Key]int64{a: 1 * gib}
	if _, refused := warmup.Evaluate(insts[:1], over, old, map[warmup.Key]int64{a: 1 * gib}); refused {
		t.Error("a replace without a bigger demand was refused for an instance that is over budget already")
	}
	if _, refused := warmup.Evaluate(insts[:1], over, old, map[warmup.Key]int64{a: 2 * gib}); !refused {
		t.Error("a bigger demand on an instance over budget was accepted")
	}
	// A policy that is made smaller is never refused.
	if _, refused := warmup.Evaluate(insts[:1], over, old, nil); refused {
		t.Error("a smaller policy was refused")
	}
}

// A policy is in or out as a whole, in the order of priority; a small policy behind a large one that does not fit is still taken.
func TestSelectInOrderOfPriority(t *testing.T) {
	in, over := warmup.Select(10, []warmup.PolicySize{{1, 100, 6}, {2, 200, 8}, {3, 100, 3}, {4, 100, 5}, {5, 50, 1}})
	// priority 200: policy 2 (8 fits); then 100: policy 1 (6 does not fit in 2), 3 (3 does not fit in 2), 4 (5 no); then 50: policy 5 (1 fits)
	if len(in) != 2 || in[0] != 2 || in[1] != 5 || len(over) != 3 || over[0] != 1 || over[1] != 3 || over[2] != 4 {
		t.Errorf("in %v over %v", in, over)
	}
	in, over = warmup.Select(10, []warmup.PolicySize{{1, 100, 20}, {2, 100, 4}})
	if len(in) != 1 || in[0] != 2 || len(over) != 1 || over[0] != 1 {
		t.Errorf("a small one behind a large one: in %v over %v", in, over)
	}
}

// fakeInspect answers the inspect of the servers with canned instances.
type fakeInspect struct {
	servers func(req wire.WarmInspectRequest) []warmup.ServerInspect
	calls   int
}

func (f *fakeInspect) Inspect(_ context.Context, req wire.WarmInspectRequest) ([]warmup.ServerInspect, error) {
	f.calls++
	return f.servers(req), nil
}

func okState(dbOID, rootOID uint32, bytes int64) wire.WarmPolicyState {
	return wire.WarmPolicyState{State: "ok", Relations: 3, ExpectedBytes: bytes, ExpectedExact: true, DatabaseOID: dbOID, RootOID: rootOID, RootSignature: "sig", RootKind: "p", PlanSignature: "p1"}
}

// cluster of two servers: s1 holds the map group primary (group 0) and a standby of group 1; s2 the primary of group 1.
func twoServers(state func(server string, inst int) wire.WarmPolicyState) func(wire.WarmInspectRequest) []warmup.ServerInspect {
	mk := func(server string, inst, group int, role string, sb string) wire.WarmInstanceInspect {
		return wire.WarmInstanceInspect{InstanceID: inst, Port: 5400 + inst, Role: role, Group: group,
			Settings: map[string]wire.WarmSetting{"shared_buffers": {Setting: sb, Unit: "8kB"}, "block_size": {Setting: "8192"}},
			Policies: []wire.WarmPolicyState{state(server, inst)}}
	}
	return func(wire.WarmInspectRequest) []warmup.ServerInspect {
		return []warmup.ServerInspect{
			{ServerID: "s1", Instances: []wire.WarmInstanceInspect{mk("s1", 1, 0, "primary", "262144"), mk("s1", 2, 1, "standby", "262144")}}, // 2 GiB pools
			{ServerID: "s2", Instances: []wire.WarmInstanceInspect{mk("s2", 1, 1, "primary", "262144")}},
		}
	}
}

func asProblem(t *testing.T, err error) *problem.Problem {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) {
		t.Fatalf("not a problem: %v", err)
	}
	return p
}

func TestPutPreviewAndAdoptAPolicy(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'admin'), ('off', false, 'off', 'admin')`)
	size := int64(512 << 20) // a quarter of the 2 GiB pool; the budget of 50 percent is 1 GiB
	insp := &fakeInspect{servers: twoServers(func(string, int) wire.WarmPolicyState { return okState(5, 7001, size) })}
	opts := func(o warmup.PolicyOptions) warmup.PolicyRequest { return warmup.PolicyRequest{Options: &o} }
	def := warmup.PolicyOptions{Enabled: true, Indexes: true, Priority: 100, TargetPercent: 95}

	// Not switched on for the database.
	if _, err := core.PutPolicy(ctx, insp, "admin", "off", "public", "orders", opts(def)); asProblem(t, err).Code != problem.WarmupDatabaseOff {
		t.Errorf("database off: %v", err)
	}
	if _, err := core.PutPolicy(ctx, insp, "admin", "nodb", "public", "orders", opts(def)); asProblem(t, err).Code != problem.WarmupDatabaseOff {
		t.Errorf("no row: %v", err)
	}
	if insp.calls != 0 {
		t.Error("a server was asked for a database that is off")
	}
	// A system schema.
	if _, err := core.PutPolicy(ctx, insp, "admin", "shop", "pg_catalog", "pg_class", opts(def)); asProblem(t, err).Code != problem.TableNotWarmable {
		t.Errorf("system schema: %v", err)
	}
	// Range checks.
	bad := def
	bad.TargetPercent = 10
	if _, err := core.PutPolicy(ctx, insp, "admin", "shop", "public", "orders", opts(bad)); asProblem(t, err).Code != problem.ValidationFailed {
		t.Errorf("target percent: %v", err)
	}

	// Create: bound to the identity on the anchor, the options kept, the revision 1.
	p, err := core.PutPolicy(ctx, insp, "alice", "shop", "public", "orders", opts(def))
	if err != nil {
		t.Fatal(err)
	}
	if p.ID == 0 || p.Revision != 1 || p.Binding.State != "ok" || p.Binding.BoundOid != 7001 || p.Binding.BoundSignature != "sig" || p.CreatedBy != "alice" || !p.Options.Indexes || p.Options.Priority != 100 {
		t.Errorf("created: %+v", p)
	}
	var relkind, boundBy string
	var dbOID int64
	_ = admin.QueryRow(ctx, `SELECT bound_relkind::text, bound_by, bound_database_oid::bigint FROM kingres_cp.warm_policy WHERE id = $1`, p.ID).Scan(&relkind, &boundBy, &dbOID)
	if relkind != "p" || boundBy != "alice" || dbOID != 5 {
		t.Errorf("binding row: %s %s %d", relkind, boundBy, dbOID)
	}
	// Replace: the revision must be the stored one.
	o2 := def
	o2.Priority = 200
	one := int64(1)
	two := int64(2)
	if _, err := core.PutPolicy(ctx, insp, "bob", "shop", "public", "orders", warmup.PolicyRequest{Options: &o2, Revision: &two}); asProblem(t, err).Code != problem.RevisionConflict {
		t.Errorf("stale revision: %v", err)
	}
	p, err = core.PutPolicy(ctx, insp, "bob", "shop", "public", "orders", warmup.PolicyRequest{Options: &o2, Revision: &one})
	if err != nil || p.Revision != 2 || p.Options.Priority != 200 || p.UpdatedBy != "bob" || p.CreatedBy != "alice" {
		t.Fatalf("replace: %v %+v", err, p)
	}
	if _, err := core.PutPolicy(ctx, insp, "bob", "shop", "public", "fresh", warmup.PolicyRequest{Options: &o2, Revision: &one}); asProblem(t, err).Code != problem.RevisionConflict {
		t.Errorf("a revision for a table without a policy: %v", err)
	}

	// The budget: another policy was seen to need 800 MiB on every instance; 512 MiB more is over the 1 GiB budget by 312 MiB.
	exec(t, admin, `INSERT INTO kingres_cp.warm_policy (database_name, schema_name, table_name, bound_database_oid, bound_table_oid, bound_relkind, bound_signature, bound_by, created_by, updated_by)
		VALUES ('shop', 'public', 'big', 5, 8, 'r', 'x', 'a', 'a', 'a')`)
	for _, k := range [][2]any{{"s1", 1}, {"s1", 2}, {"s2", 1}} {
		exec(t, admin, `INSERT INTO kingres_cp.warm_observed (policy_id, server_id, instance_id, role, state, expected_bytes) SELECT id, $1, $2, 'primary', 'warm', $3 FROM kingres_cp.warm_policy WHERE table_name = 'big'`, k[0], k[1], int64(800<<20))
	}
	_, err = core.PutPolicy(ctx, insp, "alice", "shop", "public", "second", opts(def))
	pr := asProblem(t, err)
	rows, ok := pr.Instances.([]warmup.BudgetRow)
	if pr.Code != problem.WarmBudgetExceeded || pr.Status != 409 || !ok || len(rows) != 3 || rows[0].OverByBytes == nil || *rows[0].OverByBytes != (512-224)<<20 {
		t.Fatalf("budget: %+v rows %+v", pr, rows)
	}
	var n int
	_ = admin.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.warm_policy WHERE table_name = 'second'`).Scan(&n)
	if n != 0 {
		t.Error("a refused policy was written")
	}
	// The preview gives the same figures with 200 and writes nothing.
	pv, err := core.PreviewPolicy(ctx, insp, "shop", "public", "second", opts(def))
	if err != nil || pv.Fits || len(pv.Instances) != 3 || pv.Instances[0].LeftBytes >= 0 || pv.Instances[0].UsedBytes != 800<<20 || pv.Instances[0].Bytes != size || pv.Instances[0].Relations != 3 || !pv.Instances[0].Exact {
		t.Errorf("preview: %v %+v", err, pv)
	}
	// A disabled policy takes no budget.
	off := def
	off.Enabled = false
	if _, err := core.PutPolicy(ctx, insp, "alice", "shop", "public", "second", opts(off)); err != nil {
		t.Errorf("a policy that is off: %v", err)
	}

	// The table does not exist on the anchor / the refusals of the servers.
	absent := &fakeInspect{servers: twoServers(func(string, int) wire.WarmPolicyState { return wire.WarmPolicyState{State: "absent"} })}
	if _, err := core.PutPolicy(ctx, absent, "a", "shop", "public", "ghost", opts(def)); asProblem(t, err).Code != problem.NotFound {
		t.Errorf("absent: %v", err)
	}
	for code, want := range map[string]problem.Code{"table_not_warmable": problem.TableNotWarmable, "newest_not_supported": problem.NewestNotSupported, "extension_missing": problem.ExtensionMissing, "extension_untrusted": problem.ExtensionUntrusted} {
		refuse := &fakeInspect{servers: twoServers(func(server string, inst int) wire.WarmPolicyState {
			if server == "s2" {
				return wire.WarmPolicyState{State: "failed", Code: code, Reason: "why"}
			}
			return okState(5, 7001, 1)
		})}
		if _, err := core.PutPolicy(ctx, refuse, "a", "shop", "public", "view", opts(def)); asProblem(t, err).Code != want {
			t.Errorf("%s: %v", code, err)
		}
	}

	// The budget scenario is over: the policy that held 800 MiB goes, so that adopt below is judged on its own figures.
	exec(t, admin, `DELETE FROM kingres_cp.warm_policy WHERE table_name = 'big'`)
	// Adopt: only a policy in the state tableChanged; the identity must be the one that was shown; the table must pass the acceptance.
	exec(t, admin, `UPDATE kingres_cp.warm_policy SET binding = 'tableChanged' WHERE table_name = 'orders'`)
	newTable := &fakeInspect{servers: twoServers(func(string, int) wire.WarmPolicyState { return okState(5, 9999, size) })}
	if _, err := core.AdoptPolicy(ctx, newTable, "carol", "shop", "public", "orders", warmup.AdoptRequest{ExpectedTableOID: 1234, ExpectedDatabaseOID: 5}); asProblem(t, err).Code != problem.AdoptStale {
		t.Errorf("stale: %v", err)
	}
	p, err = core.AdoptPolicy(ctx, newTable, "carol", "shop", "public", "orders", warmup.AdoptRequest{ExpectedTableOID: 9999, ExpectedDatabaseOID: 5})
	if err != nil || p.Binding.State != "ok" || p.Binding.BoundOid != 9999 || p.Revision != 3 {
		t.Fatalf("adopt: %v %+v", err, p)
	}
	_ = admin.QueryRow(ctx, `SELECT bound_by FROM kingres_cp.warm_policy WHERE table_name = 'orders'`).Scan(&boundBy)
	if boundBy != "carol" {
		t.Errorf("bound by %s", boundBy)
	}
	if _, err := core.AdoptPolicy(ctx, newTable, "carol", "shop", "public", "orders", warmup.AdoptRequest{ExpectedTableOID: 9999, ExpectedDatabaseOID: 5}); asProblem(t, err).Code != problem.PolicyBindingOK {
		t.Errorf("nothing to adopt: %v", err)
	}
	exec(t, admin, `UPDATE kingres_cp.warm_policy SET binding = 'tableMissing' WHERE table_name = 'orders'`)
	if _, err := core.AdoptPolicy(ctx, newTable, "carol", "shop", "public", "orders", warmup.AdoptRequest{ExpectedTableOID: 9999, ExpectedDatabaseOID: 5}); asProblem(t, err).Code != problem.TableNotFound {
		t.Errorf("missing: %v", err)
	}
	exec(t, admin, `UPDATE kingres_cp.warm_policy SET binding = 'tableChanged' WHERE table_name = 'orders'`)
	if _, err := core.AdoptPolicy(ctx, absent, "carol", "shop", "public", "orders", warmup.AdoptRequest{ExpectedTableOID: 9999, ExpectedDatabaseOID: 5}); asProblem(t, err).Code != problem.TableNotFound {
		t.Errorf("gone since: %v", err)
	}
	if _, err := core.AdoptPolicy(ctx, newTable, "carol", "shop", "public", "nothing", warmup.AdoptRequest{}); asProblem(t, err).Code != problem.NotFound {
		t.Errorf("no policy: %v", err)
	}
}

// The body of a policy: options that are absent keep the defaults of a new policy; an unknown member is refused.
func TestParsePolicyRequest(t *testing.T) {
	r, err := warmup.ParsePolicyRequest([]byte(`{"options": {"priority": 300, "toast": true}, "revision": 4}`))
	if err != nil || !r.Given["priority"] || !r.Given["toast"] || r.Given["enabled"] || r.Options == nil || r.Options.Priority != 300 || !r.Options.Toast || !r.Options.Indexes || !r.Options.Enabled || r.Options.TargetPercent != 95 || r.Revision == nil || *r.Revision != 4 {
		t.Errorf("%v %+v", err, r)
	}
	if r, err = warmup.ParsePolicyRequest([]byte(`{}`)); err != nil || r.Options != nil || r.Given == nil || len(r.Given) != 0 {
		t.Errorf("empty: %v %+v", err, r)
	}
	for _, bad := range []string{`{"options": {"prio": 1}}`, `{"x": 1}`, `[1]`, `{"options": {"priority": "high"}}`} {
		if _, err := warmup.ParsePolicyRequest([]byte(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// A replace whose body names only some options keeps the stored value of every other option: a paused table stays paused after {"options":{"priority":200}},
// and a preview is made against the stored values (review of pull request #93, M2).
func TestAPartialReplaceKeepsTheStoredOptions(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'admin')`)
	insp := &fakeInspect{servers: twoServers(func(string, int) wire.WarmPolicyState { return okState(5, 7001, 1<<20) })}
	n := 3
	stored := warmup.PolicyOptions{Enabled: false, Indexes: false, Toast: true, NewestPartitions: &n, Priority: 100, TargetPercent: 80}
	if _, err := core.PutPolicy(ctx, insp, "alice", "shop", "public", "orders", warmup.PolicyRequest{Options: &stored}); err != nil {
		t.Fatal(err)
	}
	req, err := warmup.ParsePolicyRequest([]byte(`{"options":{"priority":200},"revision":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.PreviewPolicy(ctx, insp, "shop", "public", "orders", req); err != nil {
		t.Fatal(err)
	}
	p, err := core.PutPolicy(ctx, insp, "bob", "shop", "public", "orders", req)
	if err != nil {
		t.Fatal(err)
	}
	o := p.Options
	if o.Priority != 200 || o.Enabled || o.Indexes || !o.Toast || o.NewestPartitions == nil || *o.NewestPartitions != 3 || o.TargetPercent != 80 {
		t.Errorf("the stored options were reset: %+v", o)
	}
	// A body without options keeps all of them; a named member, including an explicit null, is applied.
	req, _ = warmup.ParsePolicyRequest([]byte(`{"revision":2}`))
	if p, err = core.PutPolicy(ctx, insp, "bob", "shop", "public", "orders", req); err != nil || p.Options.Enabled || p.Options.Priority != 200 {
		t.Errorf("no options: %v %+v", err, p.Options)
	}
	req, _ = warmup.ParsePolicyRequest([]byte(`{"options":{"enabled":true,"newestPartitions":null},"revision":3}`))
	if p, err = core.PutPolicy(ctx, insp, "bob", "shop", "public", "orders", req); err != nil || !p.Options.Enabled || p.Options.NewestPartitions != nil || p.Options.Priority != 200 || p.Options.Indexes {
		t.Errorf("named members: %v %+v", err, p.Options)
	}
	// A new policy gets the defaults for what the body leaves out.
	req, _ = warmup.ParsePolicyRequest([]byte(`{"options":{"priority":7}}`))
	if p, err = core.PutPolicy(ctx, insp, "bob", "shop", "public", "fresh", req); err != nil || !p.Options.Enabled || !p.Options.Indexes || p.Options.TargetPercent != 95 || p.Options.Priority != 7 {
		t.Errorf("new policy: %v %+v", err, p.Options)
	}
}

// racingInspect runs a second set of the same policy while the first one is between its read of the stored values and its write.
type racingInspect struct {
	fakeInspect
	once  bool
	other func()
}

func (r *racingInspect) Inspect(ctx context.Context, req wire.WarmInspectRequest) ([]warmup.ServerInspect, error) {
	if !r.once {
		r.once = true
		r.other()
	}
	return r.fakeInspect.Inspect(ctx, req)
}

// Two partial sets that read the same revision never lose an update: the one that writes second finds the revision moved and gets revision_conflict
// instead of writing its stale merge over the other (review of pull request #93).
func TestTwoConcurrentPartialSetsDoNotLoseAnUpdate(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'admin')`)
	plain := &fakeInspect{servers: twoServers(func(string, int) wire.WarmPolicyState { return okState(5, 7001, 1<<20) })}
	def := warmup.PolicyOptions{Enabled: true, Indexes: true, Toast: true, Priority: 100, TargetPercent: 80}
	if _, err := core.PutPolicy(ctx, plain, "alice", "shop", "public", "orders", warmup.PolicyRequest{Options: &def}); err != nil {
		t.Fatal(err)
	}
	// B reads revision 1; while it works, A sets the priority (revision 2); then B writes its merge of the stale values.
	setA, _ := warmup.ParsePolicyRequest([]byte(`{"options":{"priority":200}}`))
	setB, _ := warmup.ParsePolicyRequest([]byte(`{"options":{"indexes":false}}`))
	racing := &racingInspect{fakeInspect: *plain}
	racing.other = func() {
		if _, err := core.PutPolicy(ctx, plain, "alice", "shop", "public", "orders", setA); err != nil {
			t.Error(err)
		}
	}
	_, err := core.PutPolicy(ctx, racing, "bob", "shop", "public", "orders", setB)
	if asProblem(t, err).Code != problem.RevisionConflict {
		t.Fatalf("the second writer got %v, want revision_conflict", err)
	}
	p, err := core.Policy(ctx, "shop", "public", "orders")
	if err != nil {
		t.Fatal(err)
	}
	if p.Options.Priority != 200 || !p.Options.Indexes || p.Revision != 2 {
		t.Errorf("the update of the first writer was lost or the loser wrote: %+v revision %d", p.Options, p.Revision)
	}
}
