// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// pgCore returns a Core over a real system database (every migration applied) on a private instance; each Run opens a connection of its own, so
// that the tests can write from several goroutines. The admin connection is returned for the setup of rows.
func pgCore(t *testing.T) (*warmup.Core, *pgx.Conn) {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	admin := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, admin); err != nil {
		t.Fatal(err)
	}
	run := func(ctx context.Context, f func(tx pgx.Tx) error) error {
		c := in.Connect(t, "kingres_system")
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := f(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	return warmup.New(run), admin
}

func exec(t *testing.T, c *pgx.Conn, q string, args ...any) {
	t.Helper()
	if _, err := c.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// The document is stored in kingres_cp.cluster_setting under the key warmup; nothing exists before the first write, and a writer from
// another goroutine is never lost (the advisory lock serialises the read-modify-write).
func TestPGStoreAndConcurrentUpdates(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	var n int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.cluster_setting WHERE key = 'warmup'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a document exists before the first write: %d %v", n, err)
	}
	s, err := core.Reader.Read(ctx)
	if err != nil || s.Enabled || s.Generation != 0 {
		t.Fatalf("the default: %v %+v", err, s)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := core.Service.Update(ctx, []byte(fmt.Sprintf(`{"limits": {"chunkBlocks": %d}}`, 100+i)))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err = core.Reader.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Generation != 12 {
		t.Errorf("12 writers raised the generation to %d: an update was lost", s.Generation)
	}
	// A refused update leaves the row as it is.
	if _, _, err := core.Service.Update(ctx, []byte(`{"limits": {"chunkBlocks": 1}}`)); err == nil {
		t.Fatal("an out-of-range value was stored")
	}
	if s2, _ := core.Reader.Read(ctx); s2.Generation != 12 || s2.Limits.ChunkBlocks != s.Limits.ChunkBlocks {
		t.Errorf("a refused update changed the row: %+v", s2.Limits)
	}
	// A pause is stored in the same document and an update keeps it.
	if _, err := core.Service.PauseAll(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if s3, _, err := core.Service.Update(ctx, []byte(`{"enabled": true}`)); err != nil || s3.PausedUntil == nil || s3.Generation != 14 {
		t.Errorf("the pause after an update: %v %+v", err, s3.PausedUntil)
	}
}

// The overrides of a server, the settings view, and the overview that works while the feature is off.
func TestServerSettingsViewAndOverview(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	exec(t, admin, `INSERT INTO kingres_cp.server (server_id) VALUES ('s1'), ('s2')`)
	known := func(_ context.Context, id string) (bool, error) { return id == "s1" || id == "s2", nil }
	b, r, c := 40, 32, 45
	got, err := core.SetServerSettings(ctx, "s1", "admin", warmup.ServerSettingsRequest{BudgetPercent: &b, ReadLimitMegabytesPerSecond: &r, MemoryCeilingPercent: &c}, known)
	if err != nil || got.BudgetPercent == nil || *got.BudgetPercent != 40 || got.UpdatedBy != "admin" {
		t.Fatalf("set: %v %+v", err, got)
	}
	// A second write replaces the whole row: a member that is absent removes its override.
	if got, err = core.SetServerSettings(ctx, "s1", "ops", warmup.ServerSettingsRequest{BudgetPercent: &b}, known); err != nil || got.ReadLimitMegabytesPerSecond != nil || got.MemoryCeilingPercent != nil {
		t.Fatalf("replace: %v %+v", err, got)
	}
	bad := 3
	if _, err = core.SetServerSettings(ctx, "s1", "admin", warmup.ServerSettingsRequest{BudgetPercent: &bad}, known); err == nil || problemStatus(err) != 400 {
		t.Errorf("a budget of 3: %v", err)
	}
	if _, err = core.SetServerSettings(ctx, "nope", "admin", warmup.ServerSettingsRequest{BudgetPercent: &b}, known); problemStatus(err) != 404 {
		t.Errorf("an unknown server: %v", err)
	}
	v, err := core.View(ctx)
	if err != nil || len(v.Servers) != 1 || v.Servers[0].ServerID != "s1" || v.Enabled {
		t.Fatalf("view: %v %+v", err, v.Servers)
	}
	if v.Warnings == nil {
		t.Error("warnings is null in the view (the contract says an array)")
	}
	// All three null removes the row.
	if _, err = core.SetServerSettings(ctx, "s1", "admin", warmup.ServerSettingsRequest{}, known); err != nil {
		t.Fatal(err)
	}
	if v, _ = core.View(ctx); len(v.Servers) != 0 {
		t.Errorf("the override was not removed: %+v", v.Servers)
	}
	// Overview while off: unfinished operations from the task table, a paused run with its time.
	exec(t, admin, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by) VALUES ('wal.move', 'paused', 'walmove', 's1', 'admin'), ('memory.apply', 'running', 'memory', 'apply', 'admin'), ('wal.move', 'done', 'walmove', 's2', 'admin')`)
	exec(t, admin, `INSERT INTO kingres_cp.warm_run (scope, state, started_by, paused, paused_at) VALUES ('{}', 'paused', 'ops', true, now()), ('{}', 'succeeded', 'ops', false, NULL)`)
	o, err := core.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if o.Enabled || o.Parts.Manual || len(o.Unfinished.WalMoves) != 1 || o.Unfinished.WalMoves[0].ServerID != "s1" || o.Unfinished.WalMoves[0].State != "paused" ||
		len(o.Unfinished.MemoryApplies) != 1 || len(o.PausedRuns) != 1 || o.Unfinished.StagedMemory == nil {
		t.Errorf("overview: %+v", o)
	}
}

func problemStatus(err error) int {
	if p, ok := err.(*problem.Problem); ok {
		return p.Status
	}
	return 0
}

// The databases, the policies and the runs read from the migration's tables, with pages, filters and the worst state.
func TestListsOfDatabasesPoliciesAndRuns(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	for _, d := range []string{"alpha", "beta", "gamma"} {
		exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by, installed) VALUES ($1, $2, $3, 'admin', '[]')`, d, d != "gamma", map[bool]string{true: "on", false: "off"}[d != "gamma"])
	}
	pg, err := core.Databases(ctx, store.Page{Limit: 2})
	if err != nil || len(pg.Items) != 2 || pg.NextCursor == nil || pg.Items[0].Database != "alpha" {
		t.Fatalf("page 1: %v %+v", err, pg)
	}
	pg2, err := core.Databases(ctx, store.Page{Limit: 2, Cursor: *pg.NextCursor})
	if err != nil || len(pg2.Items) != 1 || pg2.Items[0].Database != "gamma" || pg2.NextCursor != nil || pg2.Items[0].Enabled {
		t.Fatalf("page 2: %v %+v", err, pg2)
	}
	if _, err := core.Databases(ctx, store.Page{Limit: 2, Cursor: "!!"}); problemStatus(err) != 400 {
		t.Errorf("a bad cursor: %v", err)
	}

	add := func(db, table, binding string, enabled bool) int64 {
		var id int64
		if err := admin.QueryRow(ctx, `INSERT INTO kingres_cp.warm_policy (database_name, schema_name, table_name, enabled, binding, bound_database_oid, bound_table_oid, bound_relkind, bound_signature, bound_by, created_by, updated_by)
			VALUES ($1, 'public', $2, $4, $3, 1, 2, 'r', 'sig', 'admin', 'admin', 'admin') RETURNING id`, db, table, binding, enabled).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	obs := func(id int64, server string, inst int, state string) {
		exec(t, admin, `INSERT INTO kingres_cp.warm_observed (policy_id, server_id, instance_id, role, state, expected_bytes, resident_bytes, observed_at) VALUES ($1, $2, $3, 'primary', $4, 100, 90, now())`, id, server, inst, state)
	}
	pWarm := add("alpha", "t_warm", "ok", true)
	pMixed := add("alpha", "t_mixed", "ok", true)
	pNone := add("beta", "t_none", "ok", true)
	pOff := add("beta", "t_off", "ok", false)
	pGone := add("beta", "t_gone", "tableMissing", true)
	obs(pWarm, "s1", 1, "warm")
	obs(pMixed, "s1", 1, "warm")
	obs(pMixed, "s2", 1, "belowTarget")
	obs(pOff, "s1", 1, "warm")
	want := map[string]string{"t_warm": "warm", "t_mixed": "belowTarget", "t_none": "unknown", "t_off": "off", "t_gone": "tableMissing"}
	all, err := core.Policies(ctx, warmup.PolicyFilter{}, store.Page{Limit: 50})
	if err != nil || len(all.Items) != 5 {
		t.Fatalf("policies: %v %d", err, len(all.Items))
	}
	for _, p := range all.Items {
		if p.State != want[p.Table] {
			t.Errorf("%s: state %s, want %s", p.Table, p.State, want[p.Table])
		}
		if p.Instances == nil || p.Options.Priority != 100 || p.Options.TargetPercent != 95 || !p.Options.Indexes || p.Options.Toast {
			t.Errorf("%s: %+v", p.Table, p.Options)
		}
	}
	_ = pNone
	_ = pGone
	if byDB, _ := core.Policies(ctx, warmup.PolicyFilter{Database: "beta"}, store.Page{Limit: 50}); len(byDB.Items) != 3 {
		t.Errorf("database filter: %d", len(byDB.Items))
	}
	if byState, _ := core.Policies(ctx, warmup.PolicyFilter{State: "belowTarget"}, store.Page{Limit: 50}); len(byState.Items) != 1 || byState.Items[0].Table != "t_mixed" {
		t.Errorf("state filter: %+v", byState.Items)
	}
	if byBinding, _ := core.Policies(ctx, warmup.PolicyFilter{Binding: "tableMissing"}, store.Page{Limit: 50}); len(byBinding.Items) != 1 {
		t.Errorf("binding filter: %d", len(byBinding.Items))
	}
	// A page of two, then the rest; a state filter pages over the derived state.
	p1, _ := core.Policies(ctx, warmup.PolicyFilter{}, store.Page{Limit: 2})
	if len(p1.Items) != 2 || p1.NextCursor == nil {
		t.Fatalf("page 1: %+v", p1)
	}
	p2, _ := core.Policies(ctx, warmup.PolicyFilter{}, store.Page{Limit: 2, Cursor: *p1.NextCursor})
	p3, _ := core.Policies(ctx, warmup.PolicyFilter{}, store.Page{Limit: 2, Cursor: *p2.NextCursor})
	if len(p2.Items) != 2 || len(p3.Items) != 1 || p3.NextCursor != nil || p3.Items[0].ID != all.Items[4].ID {
		t.Errorf("pages: %d %d", len(p2.Items), len(p3.Items))
	}
	// One policy, and its removal.
	one, err := core.Policy(ctx, "alpha", "public", "t_mixed")
	if err != nil || len(one.Instances) != 2 || one.State != "belowTarget" {
		t.Fatalf("policy: %v %+v", err, one)
	}
	if _, err := core.Policy(ctx, "alpha", "public", "nope"); problemStatus(err) != 404 {
		t.Errorf("a table without a policy: %v", err)
	}
	if err := core.DeletePolicy(ctx, "alpha", "public", "t_mixed"); err != nil {
		t.Fatal(err)
	}
	if err := core.DeletePolicy(ctx, "alpha", "public", "t_mixed"); problemStatus(err) != 404 {
		t.Errorf("the second delete: %v", err)
	}
	var left int
	_ = admin.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.warm_observed WHERE policy_id = $1`, pMixed).Scan(&left)
	if left != 0 {
		t.Errorf("%d observed rows of a removed policy are left", left)
	}

	// Runs: newest first with a cursor, a state filter, and one run with its items and relations.
	for i := 0; i < 3; i++ {
		exec(t, admin, `INSERT INTO kingres_cp.warm_run (scope, state, started_by, relations, blocks_read) VALUES ('{}', $1, 'ops', 7, 70)`, []string{"succeeded", "failed", "succeeded"}[i])
	}
	r1, err := core.Runs(ctx, "", store.Page{Limit: 2})
	if err != nil || len(r1.Items) != 2 || r1.NextCursor == nil || r1.Items[0].ID < r1.Items[1].ID {
		t.Fatalf("runs page 1: %v %+v", err, r1)
	}
	r2, _ := core.Runs(ctx, "", store.Page{Limit: 2, Cursor: *r1.NextCursor})
	if len(r2.Items) != 1 || r2.NextCursor != nil {
		t.Errorf("runs page 2: %+v", r2)
	}
	if f, _ := core.Runs(ctx, "failed", store.Page{Limit: 50}); len(f.Items) != 1 || f.Items[0].Totals.Relations != 7 || f.Items[0].Totals.BlocksRead != 70 {
		t.Errorf("runs filter: %+v", f)
	}
	id := r1.Items[0].ID
	exec(t, admin, `INSERT INTO kingres_cp.warm_run_item (run_id, server_id, instance_id, state, relations, blocks_read) VALUES ($1, 's1', 1, 'succeeded', 3, 30)`, id)
	exec(t, admin, `INSERT INTO kingres_cp.warm_run_relation (run_id, server_id, instance_id, ordinal, relation, kind, blocks_total, blocks_read, millis, outcome) VALUES ($1, 's1', 1, 1, 'public.t', 'heap', 30, 30, 12, 'done')`, id)
	run, err := core.GetRun(ctx, id)
	if err != nil || len(run.Items) != 1 || run.Relations == nil || len(*run.Relations) != 1 || (*run.Relations)[0].Outcome != "done" {
		t.Fatalf("run: %v %+v", err, run)
	}
	if _, err := core.GetRun(ctx, 999999); problemStatus(err) != 404 {
		t.Errorf("an unknown run: %v", err)
	}
	if lst, _ := core.Runs(ctx, "", store.Page{Limit: 1}); lst.Items[0].Relations != nil {
		t.Error("a listed run carries its relations")
	}
}

// Database reads one row, nil when there is none.
func TestDatabaseRow(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	if d, err := core.Database(ctx, "shop"); err != nil || d != nil {
		t.Fatalf("no row: %v %v", d, err)
	}
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by, installed) VALUES ('shop', true, 'on', 'admin', '[{"server":"s1"}]')`)
	d, err := core.Database(ctx, "shop")
	if err != nil || d == nil || !d.Enabled || d.State != "on" || len(d.Installed) == 0 {
		t.Errorf("row: %v %+v", err, d)
	}
}
