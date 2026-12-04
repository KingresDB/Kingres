// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup/local"
)

// At most one session of each kind, and the stop session is apart from them: a reading that holds the read slot never makes the stop busy.
func TestSessionsCapAndTheStopSession(t *testing.T) {
	s := local.NewSessions()
	ctx := context.Background()
	rel1, err := s.Acquire(ctx, local.Read, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Acquire(ctx, local.Read, 0); !errors.Is(err, local.ErrBusy) {
		t.Errorf("a second reading session: %v", err)
	}
	t0 := time.Now()
	if _, err := s.Acquire(ctx, local.Read, 50*time.Millisecond); !errors.Is(err, local.ErrBusy) || time.Since(t0) < 40*time.Millisecond {
		t.Errorf("a wait that ends busy: %v after %v", err, time.Since(t0))
	}
	relC, err := s.Acquire(ctx, local.Chunk, 0)
	if err != nil {
		t.Fatalf("the chunk session beside the reading one: %v", err)
	}
	relS, err := s.Acquire(ctx, local.Stop, 0)
	if err != nil {
		t.Fatalf("the stop session while both others are held: %v", err)
	}
	if n, stop := s.Held(); n != 2 || !stop {
		t.Errorf("held %d %v", n, stop)
	}
	rel1()
	rel1() // a second release does nothing
	if _, err := s.Acquire(ctx, local.Read, 0); err != nil {
		t.Errorf("the slot did not come free: %v", err)
	}
	relC()
	relS()
	// A waiter gets the slot when it comes free within its wait.
	s2 := local.NewSessions()
	r, _ := s2.Acquire(ctx, local.Chunk, 0)
	go func() { time.Sleep(30 * time.Millisecond); r() }()
	if _, err := s2.Acquire(ctx, local.Chunk, time.Second); err != nil {
		t.Errorf("the waiter: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	s3 := local.NewSessions()
	_, _ = s3.Acquire(ctx, local.Read, 0)
	if _, err := s3.Acquire(cctx, local.Read, time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled wait: %v", err)
	}
}

func TestStartupParams(t *testing.T) {
	app, p := local.StartupParams(local.Chunk, 100*time.Millisecond, time.Second)
	if app != "kingres-warmup" || p["default_transaction_read_only"] != "on" || p["lock_timeout"] != "100" || p["statement_timeout"] != "1000" || p["idle_in_transaction_session_timeout"] != "5000" {
		t.Errorf("%s %v", app, p)
	}
	if app, _ := local.StartupParams(local.Read, 0, time.Minute); app != "kingres-warmup-read" {
		t.Errorf("read app %s", app)
	}
}

func TestBaselinesTriggerOnlyWhenTheReadsPassThePercent(t *testing.T) {
	var b local.Baselines
	if b.Due(1, 100, 1000, 5) { // no baseline yet: taken, not due
		t.Error("due without a baseline")
	}
	if b.Due(1, 140, 1000, 5) { // 40 blocks of 1000 = 4 percent
		t.Error("due at 4 percent")
	}
	if !b.Due(1, 151, 1000, 5) { // 51 blocks = 5.1 percent
		t.Error("not due at 5.1 percent")
	}
	if b.Due(1, 10, 1000, 5) { // counters were reset: baseline taken again
		t.Error("due after a reset of the counters")
	}
	if b.Due(1, 15, 1000, 5) {
		t.Error("due right after the new baseline")
	}
	b.Set(2, 500)
	if b.Due(2, 500, 1000, 5) || b.Due(2, 500, 0, 5) {
		t.Error("due without reads or without an expectation")
	}
	if got := local.Quote(`a"b`); got != `"a""b"` {
		t.Errorf("quote %s", got)
	}
}

// The trust check: installed in a schema of its own it passes; absent and untrusted are told apart and nothing is used.
func TestVerifyTrust(t *testing.T) {
	c := setup(t)
	ctx := context.Background()
	tr, err := local.VerifyTrust(ctx, c, true)
	if err != nil || tr.PrewarmSchema != `"kingres_warmup"` || tr.BuffercacheSchema != `"kingres_warmup"` {
		t.Fatalf("trust %+v %v", tr, err)
	}
	exec(t, c, "RESET default_transaction_read_only")
	exec(t, c, "DROP EXTENSION pg_buffercache")
	if _, err := local.VerifyTrust(ctx, c, true); !errors.Is(err, local.ErrExtensionMissing) || !strings.Contains(err.Error(), "pg_buffercache") {
		t.Errorf("absent: %v", err)
	}
	if _, err := local.VerifyTrust(ctx, c, false); err != nil {
		t.Errorf("the reading database is not asked for: %v", err)
	}
	// An installation in a schema that users can write (public) is untrusted.
	exec(t, c, "DROP EXTENSION pg_prewarm")
	exec(t, c, "CREATE EXTENSION pg_prewarm SCHEMA public")
	exec(t, c, "CREATE ROLE tenant")
	exec(t, c, "GRANT CREATE ON SCHEMA public TO tenant")
	_, err = local.VerifyTrust(ctx, c, false)
	if !errors.Is(err, local.ErrExtensionUntrusted) {
		t.Errorf("an extension in a schema that others may write: %v", err)
	}
	var ur *local.UntrustedReason
	if errors.As(err, &ur) && ur.Reason == "" {
		t.Error("the reason of the refusal is empty")
	}
}

// R5, R6 and R7 on a real pool: after a slice the blocks of the table are resident, the totals are read, and the blocks read from outside the
// pool by another session bring the exact reading forward.
func TestResidencyTotalsAndTheLossTrigger(t *testing.T) {
	c := setup(t)
	ctx := context.Background()
	plan, err := local.Resolve(ctx, c, "public", "plain", local.Options{Indexes: true})
	if err != nil {
		t.Fatal(err)
	}
	var root, db uint32
	_ = c.QueryRow(ctx, `SELECT 'public.plain'::pg_catalog.regclass::pg_catalog.oid`).Scan(&root)
	_ = c.QueryRow(ctx, `SELECT oid FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database()`).Scan(&db)
	p := params()
	p.Root = root
	if r := local.Slice(ctx, c, plan, local.Cursor{}, p); r.Outcome != local.OutDone {
		t.Fatalf("slice %+v", r)
	}
	res, err := local.Residency(ctx, c, `"kingres_warmup"`, []uint32{db})
	if err != nil {
		t.Fatal(err)
	}
	got := local.ResidentBlocks(res, db, plan)
	var want int64
	for _, r := range plan.Relations {
		sz, _ := local.Size(ctx, c, r.OID, 8192)
		want += sz
	}
	if got < want || want == 0 {
		t.Errorf("resident %d of %d blocks", got, want)
	}
	tot, err := local.ReadTotals(ctx, c, `"kingres_warmup"`)
	if err != nil || tot.Used == 0 || tot.Used+tot.Unused == 0 {
		t.Errorf("totals %+v %v", tot, err)
	}
	if _, err := local.Residency(ctx, c, `"kingres_warmup"`, nil); err != nil {
		t.Errorf("no database: %v", err)
	}
	// R7: the sum is read from the statistics; it only ever feeds the trigger.
	if _, err := local.BlocksRead(ctx, c, plan); err != nil {
		t.Errorf("blocks read: %v", err)
	}
	if n, err := local.BlocksRead(ctx, c, local.Plan{}); err != nil || n != 0 {
		t.Errorf("empty plan: %d %v", n, err)
	}
}

// Newest N: the N newest user partitions are kept, the default partition always, and the same user partition on every bucket counts as one.
func TestNewestPartitions(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	exec(t, in.Connect(t, "postgres"), "CREATE DATABASE warm")
	c := in.Connect(t, "warm")
	for _, q := range []string{
		`CREATE TABLE public.m (d date, v int) PARTITION BY RANGE (d)`,
		`CREATE TABLE public.m_2026_09 PARTITION OF public.m FOR VALUES FROM ('2026-09-01') TO ('2026-10-01')`,
		`CREATE TABLE public.m_2026_10 PARTITION OF public.m FOR VALUES FROM ('2026-10-01') TO ('2026-11-01')`,
		`CREATE TABLE public.m_2026_11 PARTITION OF public.m FOR VALUES FROM ('2026-11-01') TO ('2026-12-01')`,
		`CREATE TABLE public.m_old PARTITION OF public.m FOR VALUES FROM (MINVALUE) TO ('2026-09-01')`,
		`CREATE TABLE public.m_def PARTITION OF public.m DEFAULT`,
		// a user-partitioned distributed table: the range level is above the hash buckets
		`CREATE TABLE public.d (k date, v int) PARTITION BY RANGE (k)`,
		`CREATE TABLE public.d_a PARTITION OF public.d FOR VALUES FROM ('2026-01-01') TO ('2026-02-01') PARTITION BY HASH (v)`,
		`CREATE TABLE public.d_a_b0 PARTITION OF public.d_a FOR VALUES WITH (MODULUS 2, REMAINDER 0)`,
		`CREATE TABLE public.d_a_b1 PARTITION OF public.d_a FOR VALUES WITH (MODULUS 2, REMAINDER 1)`,
		`CREATE TABLE public.d_b PARTITION OF public.d FOR VALUES FROM ('2026-02-01') TO ('2026-03-01') PARTITION BY HASH (v)`,
		`CREATE TABLE public.d_b_b0 PARTITION OF public.d_b FOR VALUES WITH (MODULUS 2, REMAINDER 0)`,
		`CREATE TABLE public.d_b_b1 PARTITION OF public.d_b FOR VALUES WITH (MODULUS 2, REMAINDER 1)`,
		// not range at the user level, a two-column key and a text key
		`CREATE TABLE public.l (a int) PARTITION BY LIST (a)`,
		`CREATE TABLE public.l1 PARTITION OF public.l FOR VALUES IN (1)`,
		`CREATE TABLE public.two (a int, b int) PARTITION BY RANGE (a, b)`,
		`CREATE TABLE public.two1 PARTITION OF public.two FOR VALUES FROM (1, 1) TO (2, 2)`,
		`CREATE TABLE public.txt (a text) PARTITION BY RANGE (a)`,
		`CREATE TABLE public.txt1 PARTITION OF public.txt FOR VALUES FROM ('a') TO ('b')`,
		`CREATE TABLE public.ints (a bigint) PARTITION BY RANGE (a)`,
		`CREATE TABLE public.ints1 PARTITION OF public.ints FOR VALUES FROM (-100) TO (0)`,
		`CREATE TABLE public.ints2 PARTITION OF public.ints FOR VALUES FROM (0) TO (100)`,
		`CREATE TABLE public.ints3 PARTITION OF public.ints FOR VALUES FROM (100) TO (200)`,
	} {
		exec(t, c, q)
	}
	exec(t, c, `SET search_path = pg_catalog`)
	leaf := func(sch, tbl string, n int) []string {
		p, err := local.Resolve(ctx, c, sch, tbl, local.Options{NewestN: n})
		if err != nil {
			t.Fatalf("%s newest %d: %v", tbl, n, err)
		}
		var out []string
		for _, r := range p.Relations {
			out = append(out, strings.TrimPrefix(r.Name, "public."))
		}
		return out
	}
	if got := strings.Join(leaf("public", "m", 2), ","); got != "m_2026_10,m_2026_11,m_def" {
		t.Errorf("newest 2: %s", got)
	}
	if got := strings.Join(leaf("public", "m", 1), ","); got != "m_2026_11,m_def" {
		t.Errorf("newest 1: %s", got)
	}
	if n := len(leaf("public", "m", 10)); n != 5 {
		t.Errorf("more than there are: %d", n)
	}
	// Both buckets of the newest user partition count as one.
	if got := strings.Join(leaf("public", "d", 1), ","); got != "d_b_b0,d_b_b1" {
		t.Errorf("distributed newest 1: %s", got)
	}
	if got := strings.Join(leaf("public", "ints", 2), ","); got != "ints2,ints3" {
		t.Errorf("negative bounds: %s", got)
	}
	for _, name := range []string{"l", "two", "txt"} {
		if _, err := local.Resolve(ctx, c, "public", name, local.Options{NewestN: 1}); !errors.Is(err, local.ErrNewestNotSupported) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Without the option every leaf is planned.
	if p, _ := local.Resolve(ctx, c, "public", "m", local.Options{}); len(p.Relations) != 5 {
		t.Errorf("all: %d", len(p.Relations))
	}
}

// A slice without a given schema verifies the extension itself first: untrusted or absent means no chunk at all.
func TestSliceVerifiesTheExtensionAtItsStart(t *testing.T) {
	c := setup(t)
	ctx := context.Background()
	plan, _ := local.Resolve(ctx, c, "public", "plain", local.Options{})
	var root uint32
	_ = c.QueryRow(ctx, `SELECT 'public.plain'::pg_catalog.regclass::pg_catalog.oid`).Scan(&root)
	p := params()
	p.ExtSchema = ""
	p.Root = root
	if r := local.Slice(ctx, c, plan, local.Cursor{}, p); r.Outcome != local.OutDone || r.Err != nil {
		t.Fatalf("trusted: %+v", r)
	}
	exec(t, c, "RESET default_transaction_read_only")
	exec(t, c, "DROP EXTENSION pg_buffercache")
	exec(t, c, "DROP EXTENSION pg_prewarm")
	if r := local.Slice(ctx, c, plan, local.Cursor{}, p); r.Outcome != local.OutFailed || !errors.Is(r.Err, local.ErrExtensionMissing) || r.Counters.Chunks != 0 {
		t.Errorf("absent: %+v", r)
	}
	exec(t, c, "CREATE EXTENSION pg_prewarm SCHEMA public")
	exec(t, c, "CREATE ROLE tenant2")
	exec(t, c, "GRANT CREATE ON SCHEMA public TO tenant2")
	if r := local.Slice(ctx, c, plan, local.Cursor{}, p); !errors.Is(r.Err, local.ErrExtensionUntrusted) || r.Counters.Chunks != 0 {
		t.Errorf("untrusted: %+v", r)
	}
}
