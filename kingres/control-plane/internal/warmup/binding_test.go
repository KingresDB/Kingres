// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// byPolicy answers the inspect of every policy of the request on every instance with the state that the test names for the policy id.
func byPolicy(states map[int64]wire.WarmPolicyState) func(wire.WarmInspectRequest) []warmup.ServerInspect {
	return func(req wire.WarmInspectRequest) []warmup.ServerInspect {
		mk := func(inst, group int, role string) wire.WarmInstanceInspect {
			in := wire.WarmInstanceInspect{InstanceID: inst, Port: 5400 + inst, Role: role, Group: group,
				Settings: map[string]wire.WarmSetting{"shared_buffers": {Setting: "262144", Unit: "8kB"}, "block_size": {Setting: "8192"}}}
			for _, d := range req.Databases {
				for _, p := range d.Policies {
					st := states[p.PolicyID]
					st.PolicyID, st.Database = p.PolicyID, d.Name
					in.Policies = append(in.Policies, st)
				}
			}
			return in
		}
		return []warmup.ServerInspect{{ServerID: "s1", Instances: []wire.WarmInstanceInspect{mk(1, 0, "primary")}}, {ServerID: "s2", Instances: []wire.WarmInstanceInspect{mk(1, 1, "primary")}}}
	}
}

func addPolicy(t *testing.T, c *pgx.Conn, table string, tableOID, dbOID int) int64 {
	t.Helper()
	var id int64
	if err := c.QueryRow(context.Background(), `INSERT INTO kingres_cp.warm_policy (database_name, schema_name, table_name, bound_database_oid, bound_table_oid, bound_relkind, bound_signature, bound_by, created_by, updated_by)
		VALUES ('shop', 'public', $1, $2, $3, 'r', 'sig', 'a', 'a', 'a') RETURNING id`, table, dbOID, tableOID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func bindingOf(t *testing.T, c *pgx.Conn, id int64) (string, bool) {
	t.Helper()
	var b string
	var checked bool
	if err := c.QueryRow(context.Background(), `SELECT binding, binding_checked_at IS NOT NULL FROM kingres_cp.warm_policy WHERE id = $1`, id).Scan(&b, &checked); err != nil {
		t.Fatal(err)
	}
	return b, checked
}

// The check of the keeper: no row on the anchor is tableMissing, another oid (of the table or of the database) is tableChanged, the same is ok; a
// policy of a database that is off is not looked at; an answer that is an error of the extension changes nothing; and the check of the keeper never
// adopts: a policy in tableChanged stays so, whatever the signature says.
func TestTheKeeperChecksTheBindings(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'a')`)
	unwarm := addPolicy(t, admin, "unwarm", 106, 5)
	same, gone, other, otherDB, broken := addPolicy(t, admin, "same", 100, 5), addPolicy(t, admin, "gone", 101, 5), addPolicy(t, admin, "other", 102, 5), addPolicy(t, admin, "otherdb", 103, 5), addPolicy(t, admin, "broken", 104, 5)
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('cold', false, 'off', 'a')`)
	cold := addPolicy(t, admin, "cold", 105, 5)
	exec(t, admin, `UPDATE kingres_cp.warm_policy SET database_name = 'cold' WHERE id = $1`, cold)
	insp := &fakeInspect{servers: byPolicy(map[int64]wire.WarmPolicyState{
		same:    {State: "ok", RootOID: 100, DatabaseOID: 5, RootSignature: "sig"},
		gone:    {State: "absent"},
		other:   {State: "ok", RootOID: 999, DatabaseOID: 5, RootSignature: "sig"}, // another table with the same columns: still not the table
		otherDB: {State: "ok", RootOID: 103, DatabaseOID: 77},
		broken:  {State: "failed", Code: "extension_missing"},
		// a table that cannot be warmed but whose identity was read: the identity still counts
		unwarm: {State: "failed", Code: "table_not_warmable", RootOID: 888, DatabaseOID: 5},
	})}
	n, err := core.CheckBindings(ctx, insp)
	if err != nil || n != 4 {
		t.Fatalf("changed %d: %v", n, err)
	}
	for id, want := range map[int64]string{same: "ok", gone: "tableMissing", other: "tableChanged", otherDB: "tableChanged", broken: "ok", unwarm: "tableChanged", cold: "ok"} {
		if got, _ := bindingOf(t, admin, id); got != want {
			t.Errorf("policy %d: %s, want %s", id, got, want)
		}
	}
	if _, checked := bindingOf(t, admin, same); !checked {
		t.Error("the time of the check is not recorded")
	}
	if _, checked := bindingOf(t, admin, cold); checked {
		t.Error("a policy of a database that is off was looked at")
	}
	// A second pass changes nothing and a policy that came back (the table is made again with the old identity) is ok again.
	if n, _ = core.CheckBindings(ctx, insp); n != 0 {
		t.Errorf("second pass changed %d", n)
	}
	insp2 := &fakeInspect{servers: byPolicy(map[int64]wire.WarmPolicyState{gone: {State: "ok", RootOID: 101, DatabaseOID: 5}, other: {State: "ok", RootOID: 102, DatabaseOID: 5}})}
	if n, _ = core.CheckBindings(ctx, insp2); n != 2 {
		t.Errorf("recovery changed %d", n)
	}
	if b, _ := bindingOf(t, admin, other); b != "ok" {
		t.Errorf("a table that came back: %s", b)
	}
}

// Rebind follows a table whose oid changed on purpose; it does nothing while the feature is off, for a table without a policy, or when the table is
// not on the anchor.
func TestRebindFollowsTheTable(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	id := addPolicy(t, admin, "orders", 100, 5)
	exec(t, admin, `UPDATE kingres_cp.warm_policy SET binding = 'tableChanged' WHERE id = $1`, id)
	insp := &fakeInspect{servers: byPolicy(map[int64]wire.WarmPolicyState{id: {State: "ok", RootOID: 555, DatabaseOID: 5, RootSignature: "new", RootKind: "p"}})}
	if err := core.Rebind(ctx, insp, "shop", "public", "orders"); err != nil || insp.calls != 0 {
		t.Fatalf("while off: %v, %d calls", err, insp.calls)
	}
	if _, _, err := core.Service.Update(ctx, []byte(`{"enabled": true}`)); err != nil {
		t.Fatal(err)
	}
	if err := core.Rebind(ctx, insp, "shop", "public", "nothing"); err != nil || insp.calls != 0 {
		t.Errorf("a table without a policy: %v %d", err, insp.calls)
	}
	if err := core.Rebind(ctx, insp, "shop", "public", "orders"); err != nil {
		t.Fatal(err)
	}
	p, err := core.Policy(ctx, "shop", "public", "orders")
	if err != nil || p.Binding.State != "ok" || p.Binding.BoundOid != 555 || p.Binding.BoundSignature != "new" || p.Revision != 2 {
		t.Fatalf("rebound: %v %+v", err, p.Binding)
	}
	var by, kind string
	_ = admin.QueryRow(ctx, `SELECT bound_by, bound_relkind::text FROM kingres_cp.warm_policy WHERE id = $1`, id).Scan(&by, &kind)
	if by != "system" || kind != "p" {
		t.Errorf("bound by %s kind %s", by, kind)
	}
	// The table is not on the anchor: left to the keeper.
	gone := &fakeInspect{servers: byPolicy(map[int64]wire.WarmPolicyState{id: {State: "absent"}})}
	if err := core.Rebind(ctx, gone, "shop", "public", "orders"); err != nil {
		t.Fatal(err)
	}
	if p, _ = core.Policy(ctx, "shop", "public", "orders"); p.Binding.BoundOid != 555 || p.Revision != 2 {
		t.Errorf("an absent table was rebound: %+v", p.Binding)
	}
	// The drop of a database removes its policies and its switch.
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'a')`)
	if err := core.DropDatabase(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM kingres_cp.warm_policy) + (SELECT count(*) FROM kingres_cp.warm_database)`).Scan(&n)
	if n != 0 {
		t.Errorf("%d rows are left of a dropped database", n)
	}
}

// The budget arithmetic of adopt: the table now at the name may be larger than the one the policy was made for.
func TestAdoptRunsTheBudget(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'a')`)
	id := addPolicy(t, admin, "orders", 100, 5)
	exec(t, admin, `UPDATE kingres_cp.warm_policy SET binding = 'tableChanged' WHERE id = $1`, id)
	huge := &fakeInspect{servers: byPolicy(map[int64]wire.WarmPolicyState{0: {State: "ok", RootOID: 999, DatabaseOID: 5, ExpectedBytes: 3 * gib, ExpectedExact: true, RootSignature: "s"}})}
	_, err := core.AdoptPolicy(ctx, huge, "carol", "shop", "public", "orders", warmup.AdoptRequest{ExpectedTableOID: 999, ExpectedDatabaseOID: 5})
	if p := asProblem(t, err); p.Code != problem.WarmBudgetExceeded || p.Instances == nil {
		t.Errorf("a table that does not fit was adopted: %v", err)
	}
	if b, _ := bindingOf(t, admin, id); b != "tableChanged" {
		t.Errorf("a refused adopt changed the binding: %s", b)
	}
	small := &fakeInspect{servers: byPolicy(map[int64]wire.WarmPolicyState{0: {State: "ok", RootOID: 999, DatabaseOID: 5, ExpectedBytes: 1 << 20, ExpectedExact: true, RootSignature: "s"}})}
	if _, err := core.AdoptPolicy(ctx, small, "carol", "shop", "public", "orders", warmup.AdoptRequest{ExpectedTableOID: 999, ExpectedDatabaseOID: 5}); err != nil {
		t.Errorf("a table that fits: %v", err)
	}
}

// The report: a refresh reads every server, stores the figures (null where nothing was read), and a GET returns the stored one.
func TestTheReportIsStoredAndReadBack(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	if r, err := core.StoredReport(ctx); err != nil || r.GeneratedAt != nil || r.Servers == nil || len(r.Servers) != 0 {
		t.Fatalf("before any: %v %+v", err, r)
	}
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'a')`)
	id := addPolicy(t, admin, "orders", 100, 5)
	resident := int64(100 << 20)
	insp := &fakeInspect{servers: func(req wire.WarmInspectRequest) []warmup.ServerInspect {
		st := wire.WarmPolicyState{State: "ok", RootOID: 100, DatabaseOID: 5, ExpectedBytes: 300 << 20, ExpectedExact: req.Exact}
		if req.ReadBuffers {
			st.ResidentBytes = &resident
		}
		return byPolicy(map[int64]wire.WarmPolicyState{id: st})(req)
	}}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	rep, err := core.RefreshReport(ctx, insp, true, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.GeneratedAt == nil || !rep.Exact || len(rep.Servers) != 2 || rep.WarmSet.Bytes == nil || *rep.WarmSet.Bytes != 600<<20 || rep.WarmSet.Fits == nil || !*rep.WarmSet.Fits {
		t.Fatalf("report: %+v", rep)
	}
	in := rep.Servers[0].Instances[0]
	if in.SharedBuffersBytes == nil || *in.SharedBuffersBytes != 2*gib || in.BudgetBytes != gib || in.WarmSetBytes != 300<<20 || !in.WarmSetExact || !in.Fits || in.ResidentWarmBytes == nil || *in.ResidentWarmBytes != resident || in.ShardGroupID != 0 {
		t.Errorf("instance: %+v", in)
	}
	if in.WorkMemBytes != nil || rep.Servers[0].PhysicalMemoryMegabytes != nil || rep.Servers[0].QuotaMegabytes != nil {
		t.Error("a figure that was not read is not null")
	}
	stored, err := core.StoredReport(ctx)
	if err != nil || stored.GeneratedAt == nil || !stored.GeneratedAt.Equal(now) || len(stored.Servers) != 2 {
		t.Errorf("stored: %v %+v", err, stored)
	}
	// Without the exact reading the residency is not read: null, never a guess.
	rep, err = core.RefreshReport(ctx, insp, false, now)
	if err != nil || rep.Servers[0].Instances[0].ResidentWarmBytes != nil || rep.Exact {
		t.Errorf("inexact: %v %+v", err, rep.Servers[0].Instances[0])
	}
	// A server that cannot be read makes the refresh a 503 and stores nothing new.
	failing := failInspect{}
	if _, err := core.RefreshReport(ctx, failing, true, now.Add(time.Hour)); asProblem(t, err).Code != problem.WarmupBusy {
		t.Errorf("an unreachable server: %v", err)
	}
	if stored, _ = core.StoredReport(ctx); !stored.GeneratedAt.Equal(now) {
		t.Error("a failed refresh replaced the stored report")
	}
}

type failInspect struct{}

func (failInspect) Inspect(context.Context, wire.WarmInspectRequest) ([]warmup.ServerInspect, error) {
	return nil, context.DeadlineExceeded
}
