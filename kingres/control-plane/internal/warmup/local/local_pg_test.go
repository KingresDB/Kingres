// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup/local"
)

func exec(t *testing.T, c *pgx.Conn, q string, args ...any) {
	t.Helper()
	if _, err := c.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// setup makes a database with pg_prewarm and pg_buffercache in their own schema, a hash-partitioned table with indexes and a TOAST column, a plain
// table, an unlogged table and a table of another access method, and returns a connection with the session parameters of the phase.
func setup(t *testing.T) *pgx.Conn {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	exec(t, in.Connect(t, "postgres"), "CREATE DATABASE warm")
	c := in.Connect(t, "warm")
	for _, q := range []string{
		`CREATE SCHEMA kingres_warmup`,
		`CREATE EXTENSION pg_prewarm SCHEMA kingres_warmup`,
		`CREATE EXTENSION pg_buffercache SCHEMA kingres_warmup`,
		`CREATE TABLE public.events (id int, body text, at timestamptz) PARTITION BY HASH (id)`,
		`CREATE TABLE public.events_b0 PARTITION OF public.events FOR VALUES WITH (MODULUS 3, REMAINDER 0)`,
		`CREATE TABLE public.events_b1 PARTITION OF public.events FOR VALUES WITH (MODULUS 3, REMAINDER 1)`,
		`CREATE TABLE public.events_b2 PARTITION OF public.events FOR VALUES WITH (MODULUS 3, REMAINDER 2)`,
		`CREATE INDEX events_at ON public.events (at)`,
		`INSERT INTO public.events SELECT g, repeat('x', 3000) || g, now() FROM generate_series(1, 3000) g`,
		`CREATE TABLE public.plain (a int PRIMARY KEY, b text)`,
		`INSERT INTO public.plain SELECT g, 'v' || g FROM generate_series(1, 2000) g`,
		`CREATE UNLOGGED TABLE public.volatile (a int)`,
		`CREATE TABLE public.empty (a int)`,
		`CHECKPOINT`,
	} {
		exec(t, c, q)
	}
	_ = ctx
	// The session of the phase: the path forced to pg_catalog and read-only, as the cluster service will open it.
	exec(t, c, `SET search_path = pg_catalog`)
	exec(t, c, `SET default_transaction_read_only = on`)
	return c
}

func names(p local.Plan) []string {
	var out []string
	for _, r := range p.Relations {
		out = append(out, r.Kind+":"+r.Name)
	}
	return out
}

func TestResolveFindsLeavesIndexesAndToastInTheOrderOfTheDesign(t *testing.T) {
	c := setup(t)
	ctx := context.Background()
	p, err := local.Resolve(ctx, c, "public", "events", local.Options{Indexes: true, Toast: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Root.Relkind != "p" || p.Root.Signature == "" || p.Signature == "" {
		t.Errorf("root %+v", p.Root)
	}
	var idx, heap, toast int
	order := ""
	for _, r := range p.Relations {
		switch r.Kind {
		case local.KindIndex:
			idx++
			order += "i"
		case local.KindHeap:
			heap++
			order += "h"
			if r.Name == "public.events" {
				t.Error("the partitioned root is planned: only leaves are")
			}
		case local.KindToast:
			toast++
			order += "t"
		}
	}
	// 3 leaves, an index of each leaf and the index of each TOAST table (6 indexes), a TOAST table of each leaf; indexes first, then the heap, then the TOAST relations.
	if heap != 3 || idx != 6 || toast != 3 || order != "iiiiiihhhttt" {
		t.Errorf("order %s (%d %d %d): %v", order, idx, heap, toast, names(p))
	}
	// Without the options only the heap leaves are planned.
	p2, _ := local.Resolve(ctx, c, "public", "events", local.Options{})
	if len(p2.Relations) != 3 {
		t.Errorf("heap only: %v", names(p2))
	}
	// The same catalog gives the same plan, and a changed catalog gives another signature.
	p3, _ := local.Resolve(ctx, c, "public", "events", local.Options{Indexes: true, Toast: true})
	if p3.Signature != p.Signature {
		t.Error("the signature of the same plan differs")
	}
	if p4, _ := local.Resolve(ctx, c, "public", "events", local.Options{}); p4.Signature == p.Signature {
		t.Error("another set of relations has the same signature")
	}
	// A plain table is a leaf by itself; its primary key is its index.
	pp, err := local.Resolve(ctx, c, "public", "plain", local.Options{Indexes: true})
	if err != nil || len(pp.Relations) != 2 || pp.Relations[0].Kind != local.KindIndex || pp.Relations[1].Kind != local.KindHeap {
		t.Errorf("plain: %v %v", err, names(pp))
	}
}

func TestResolveRefusesWhatCannotBeWarmed(t *testing.T) {
	c := setup(t)
	ctx := context.Background()
	if _, err := local.Resolve(ctx, c, "public", "volatile", local.Options{}); !errors.Is(err, local.ErrNotWarmable) {
		t.Errorf("an unlogged table: %v", err)
	}
	if _, err := local.Resolve(ctx, c, "public", "nowhere", local.Options{}); !errors.Is(err, local.ErrAbsent) {
		t.Errorf("a table that is not there: %v", err)
	}
	if _, err := local.Resolve(ctx, c, "public", "events", local.Options{MaxRelations: 2}); !errors.Is(err, local.ErrTooManyRelations) {
		t.Errorf("the cap of relations: %v", err)
	}
	if _, err := local.Resolve(ctx, c, "public", "events", local.Options{NewestN: 2}); !errors.Is(err, local.ErrNewestNotSupported) {
		t.Errorf("newest N: %v", err)
	}
	// A view and a partition on its own are not roots.
	exec(t, c, "RESET default_transaction_read_only")
	exec(t, c, "CREATE VIEW public.v AS SELECT 1 AS x")
	if _, err := local.Resolve(ctx, c, "public", "v", local.Options{}); !errors.Is(err, local.ErrAbsent) {
		t.Errorf("a view: %v", err)
	}
	if _, err := local.Resolve(ctx, c, "public", "events_b0", local.Options{}); !errors.Is(err, local.ErrAbsent) {
		t.Errorf("a partition on its own: %v", err)
	}
}

// R2 takes no relation lock: during the resolution the session holds no lock on a user relation (design test R-2, only what the query reads).
func TestResolveTakesNoLockOnTheTables(t *testing.T) {
	c := setup(t)
	ctx := context.Background()
	exec(t, c, "RESET default_transaction_read_only")
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := local.Resolve(ctx, tx, "public", "events", local.Options{Indexes: true, Toast: true}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_locks l JOIN pg_catalog.pg_class c ON c.oid = l.relation JOIN pg_catalog.pg_namespace s ON s.oid = c.relnamespace
		WHERE l.pid = pg_catalog.pg_backend_pid() AND s.nspname = 'public'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the resolution holds %d locks on tables of the user", n)
	}
}

func resident(t *testing.T, c *pgx.Conn, rel string) int64 {
	t.Helper()
	var n int64
	if err := c.QueryRow(context.Background(), `SELECT count(*) FROM kingres_warmup.pg_buffercache b WHERE b.relfilenode = pg_catalog.pg_relation_filenode($1::pg_catalog.regclass)
		AND b.reldatabase = (SELECT oid FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database()) AND b.relforknumber = 0`, rel).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func params() local.SliceParams {
	return local.SliceParams{ExtSchema: `"kingres_warmup"`, BlockSize: 8192, Deadline: time.Now().Add(time.Minute), ChunkBlocks: 16, TargetMillis: 100}
}

// A slice reads the whole plan into the buffers: the blocks of every leaf are resident afterwards, the counters say what was passed, and the
// cursor ends at the end of the plan.
func TestSliceWarmsThePlan(t *testing.T) {
	c := setup(t)
	ctx := context.Background()
	// Push the table out of the pool: a new session cannot evict on demand, so the test only checks the end state.
	plan, err := local.Resolve(ctx, c, "public", "plain", local.Options{Indexes: true})
	if err != nil {
		t.Fatal(err)
	}
	var root uint32
	if err := c.QueryRow(ctx, `SELECT 'public.plain'::pg_catalog.regclass::pg_catalog.oid`).Scan(&root); err != nil {
		t.Fatal(err)
	}
	p := params()
	p.Root = root
	res := local.Slice(ctx, c, plan, local.Cursor{}, p)
	if res.Outcome != local.OutDone || res.Cursor.Ordinal != len(plan.Relations) || res.Counters.Relations != 2 || res.Counters.BlocksPassed == 0 || res.Counters.Chunks < 2 {
		t.Fatalf("slice: %+v", res)
	}
	if resident(t, c, "public.plain") == 0 {
		t.Error("no block of the table is resident after the slice")
	}
	// A cursor of another plan starts the plan again; a cursor at the end of the same plan has nothing left.
	res2 := local.Slice(ctx, c, plan, res.Cursor, p)
	if res2.Outcome != local.OutDone || res2.Counters.Chunks != 0 {
		t.Errorf("a finished plan did work: %+v", res2)
	}
	other := local.Cursor{PlanSignature: "another", Ordinal: 99, Block: 5}
	if r3 := local.Slice(ctx, c, plan, other, p); r3.Counters.Relations != 2 {
		t.Errorf("a cursor of another plan was not started again: %+v", r3)
	}
}

// The deadline and the stop flag end a slice between two chunks, and the cursor says where it goes on; the slice goes on from it.
func TestSliceGivesWayAndGoesOnFromTheCursor(t *testing.T) {
	c := setup(t)
	ctx := context.Background()
	plan, _ := local.Resolve(ctx, c, "public", "events", local.Options{})
	var root uint32
	_ = c.QueryRow(ctx, `SELECT 'public.events'::pg_catalog.regclass::pg_catalog.oid`).Scan(&root)
	p := params()
	p.Root = root
	p.ChunkBlocks = 4
	p.TargetMillis = 100000 // keeps the chunk at 4
	stops := 0
	p.Stop = func() bool { stops++; return stops > 3 }
	r := local.Slice(ctx, c, plan, local.Cursor{}, p)
	if r.Outcome != local.OutGaveWay || r.Counters.Chunks != 3 || r.Cursor.Block == 0 && r.Cursor.Ordinal == 0 {
		t.Fatalf("stop: %+v", r)
	}
	p.Stop = nil
	r2 := local.Slice(ctx, c, plan, r.Cursor, p)
	if r2.Outcome != local.OutDone {
		t.Fatalf("continue: %+v", r2)
	}
	// A deadline that has passed does nothing at all.
	p.Deadline = time.Now().Add(-time.Second)
	if r3 := local.Slice(ctx, c, plan, local.Cursor{}, p); r3.Outcome != local.OutGaveWay || r3.Counters.Chunks != 0 {
		t.Errorf("past deadline: %+v", r3)
	}
}

// The rate limit makes the slice wait (the test records the sleeps instead of sleeping).
func TestSliceHonoursTheReadLimit(t *testing.T) {
	c := setup(t)
	ctx := context.Background()
	plan, _ := local.Resolve(ctx, c, "public", "plain", local.Options{})
	var root uint32
	_ = c.QueryRow(ctx, `SELECT 'public.plain'::pg_catalog.regclass::pg_catalog.oid`).Scan(&root)
	p := params()
	p.Root = root
	p.ChunkBlocks = 2
	p.TargetMillis = 100000
	p.ReadLimitBytesPerSecond = 8192 // one block a second
	var slept time.Duration
	p.Sleep = func(_ context.Context, d time.Duration) { slept += d }
	r := local.Slice(ctx, c, plan, local.Cursor{}, p)
	if r.Outcome != local.OutDone || slept < time.Second {
		t.Errorf("outcome %s, slept %v for %d blocks at one block a second", r.Outcome, slept, r.Counters.BlocksPassed)
	}
}

// A relation that another session holds under ACCESS EXCLUSIVE is "locked": the slice stops at once, never waits beyond lock_timeout and takes
// no retry of its own; when the lock is gone it goes on.
func TestSliceMeetsALock(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	exec(t, in.Connect(t, "postgres"), "CREATE DATABASE warm")
	c := in.Connect(t, "warm")
	blocker := in.Connect(t, "warm")
	for _, q := range []string{`CREATE SCHEMA kingres_warmup`, `CREATE EXTENSION pg_prewarm SCHEMA kingres_warmup`, `CREATE TABLE public.t (a int, b text)`,
		`INSERT INTO public.t SELECT g, repeat('y', 100) FROM generate_series(1, 5000) g`} {
		exec(t, c, q)
	}
	exec(t, c, `SET search_path = pg_catalog`)
	exec(t, c, `SET lock_timeout = '100ms'`)
	plan, err := local.Resolve(ctx, c, "public", "t", local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var root uint32
	_ = c.QueryRow(ctx, `SELECT 'public.t'::pg_catalog.regclass::pg_catalog.oid`).Scan(&root)
	tx, err := blocker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE public.t IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	p := params()
	p.Root = root
	t0 := time.Now()
	r := local.Slice(ctx, c, plan, local.Cursor{}, p)
	if r.Outcome != local.OutLocked || time.Since(t0) > 5*time.Second || r.Counters.BlocksPassed != 0 {
		t.Errorf("locked: %+v after %v", r, time.Since(t0))
	}
	_ = tx.Rollback(ctx)
	if r2 := local.Slice(ctx, c, plan, r.Cursor, p); r2.Outcome != local.OutDone {
		t.Errorf("after the lock was released: %+v", r2)
	}
}

// R3: a leaf that was detached is no longer attached to the root, and the slice says the plan changed.
func TestADetachedLeafChangesThePlan(t *testing.T) {
	c := setup(t)
	ctx := context.Background()
	plan, _ := local.Resolve(ctx, c, "public", "events", local.Options{})
	var root uint32
	_ = c.QueryRow(ctx, `SELECT 'public.events'::pg_catalog.regclass::pg_catalog.oid`).Scan(&root)
	ok, err := local.Attached(ctx, c, plan.Relations[0].OID, root)
	if err != nil || !ok {
		t.Fatalf("attached: %v %v", ok, err)
	}
	exec(t, c, "RESET default_transaction_read_only")
	exec(t, c, "ALTER TABLE public.events DETACH PARTITION public.events_b0")
	if ok, _ := local.Attached(ctx, c, plan.Relations[0].OID, root); ok && plan.Relations[0].Name == "public.events_b0" {
		t.Error("a detached leaf is still attached")
	}
	p := params()
	p.Root = root
	// The plan is of the old catalog; the slice finds the detached leaf (the first in OID order is events_b0) and stops with "changed".
	r := local.Slice(ctx, c, plan, local.Cursor{}, p)
	if r.Outcome != local.OutChanged {
		t.Errorf("outcome %s", r.Outcome)
	}
	// The new plan has two leaves and another signature.
	np, _ := local.Resolve(ctx, c, "public", "events", local.Options{})
	if len(np.Relations) != 2 || np.Signature == plan.Signature {
		t.Errorf("new plan: %v", names(np))
	}
}

func TestClassify(t *testing.T) {
	if local.Classify(nil) != local.OutOK {
		t.Error("nil")
	}
	if local.Classify(errors.New("x")) != local.OutFailed {
		t.Error("other")
	}
}
