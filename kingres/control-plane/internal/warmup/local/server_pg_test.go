// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup/local"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// fakeInstances gives the server one instance whose sessions are plain connections with the startup parameters of the kind set the way the
// cluster service sets them (the path forced to pg_catalog, read-only, the timeouts).
type fakeInstances struct {
	t     *testing.T
	in    *pgtest.Instance
	opens map[string]int
}

func (f *fakeInstances) List() []local.InstanceRef {
	return []local.InstanceRef{{ID: 1, Port: 5432, Role: "primary"}}
}

func (f *fakeInstances) Open(ctx context.Context, _ local.InstanceRef, db string, kind local.SessionKind, lock, statement time.Duration) (local.Conn, error) {
	app, params := local.StartupParams(kind, lock, statement)
	f.opens[app]++
	c := f.in.Connect(f.t, db)
	for k, v := range params {
		if _, err := c.Exec(ctx, fmt.Sprintf("SET %s = '%s'", k, v)); err != nil {
			return nil, err
		}
	}
	if _, err := c.Exec(ctx, "SET search_path = pg_catalog"); err != nil {
		return nil, err
	}
	return conn{c}, nil
}

type conn struct{ *pgx.Conn }

func (c conn) Close(ctx context.Context) error { return nil } // the test closes its connections at the end

func newServer(t *testing.T) (*local.Server, *pgx.Conn, *fakeInstances) {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	exec(t, in.Connect(t, "postgres"), "CREATE DATABASE warm")
	c := in.Connect(t, "warm")
	for _, q := range []string{`CREATE SCHEMA kingres_warmup`, `CREATE EXTENSION pg_prewarm SCHEMA kingres_warmup`, `CREATE EXTENSION pg_buffercache SCHEMA kingres_warmup`,
		`CREATE TABLE public.a (id int PRIMARY KEY, v text)`, `INSERT INTO public.a SELECT g, repeat('a', 200) FROM generate_series(1, 4000) g`,
		`CREATE TABLE public.b (id int, v text)`, `INSERT INTO public.b SELECT g, repeat('b', 200) FROM generate_series(1, 4000) g`} {
		exec(t, c, q)
	}
	_ = ctx
	fi := &fakeInstances{t: t, in: in, opens: map[string]int{}}
	return &local.Server{Instances: fi, BusyWait: 50 * time.Millisecond}, c, fi
}

// refsN is refs with the first n policies only.
func refsN(n int) []wire.WarmDatabaseRef {
	r := refs()
	r[0].Policies = r[0].Policies[:n]
	return r
}

func refs() []wire.WarmDatabaseRef {
	return []wire.WarmDatabaseRef{{Name: "warm", Policies: []wire.WarmPolicyRef{
		{PolicyID: 7, Schema: "public", Table: "a", Options: wire.WarmOptions{Indexes: true}},
		{PolicyID: 8, Schema: "public", Table: "b"},
		{PolicyID: 9, Schema: "public", Table: "nowhere"},
	}}}
}

func TestInspectReportsPlansSizesAndResidency(t *testing.T) {
	s, _, fi := newServer(t)
	ctx := context.Background()
	res := s.Inspect(ctx, wire.WarmInspectRequest{Databases: refs(), Exact: true})
	if len(res.Instances) != 1 || res.Instances[0].Error != "" || res.Instances[0].Role != "primary" || res.Instances[0].InRecovery {
		t.Fatalf("instance: %+v", res.Instances)
	}
	in := res.Instances[0]
	if in.Settings["block_size"].Setting != "8192" || in.Settings["shared_buffers"].Unit != "8kB" {
		t.Errorf("settings: %v", in.Settings)
	}
	byID := map[int64]wire.WarmPolicyState{}
	for _, p := range in.Policies {
		byID[p.PolicyID] = p
	}
	a, b, gone := byID[7], byID[8], byID[9]
	if a.State != "ok" || a.Relations != 2 || a.ExpectedBytes <= 0 || !a.ExpectedExact || a.PlanSignature == "" || a.ResidentBytes != nil {
		t.Errorf("a: %+v", a)
	}
	if b.State != "ok" || b.Relations != 1 || gone.State != "absent" {
		t.Errorf("b %+v gone %+v", b, gone)
	}
	if fi.opens["kingres-warmup-read"] == 0 || fi.opens["kingres-warmup"] != 0 {
		t.Errorf("sessions opened: %v (an inspect uses the reading session only)", fi.opens)
	}
	// With the buffers read, the residency is a figure from the pool, and the totals come with it; before the slice little of table b is resident.
	res = s.Inspect(ctx, wire.WarmInspectRequest{Databases: refs(), ReadBuffers: true, ReadingDatabase: "warm"})
	in = res.Instances[0]
	for _, p := range in.Policies {
		if p.State == "ok" && (p.ResidentBytes == nil || p.ExpectedExact) {
			t.Errorf("policy %d: resident %v exact %v", p.PolicyID, p.ResidentBytes, p.ExpectedExact)
		}
	}
	if in.Totals == nil || in.Totals.Used == 0 {
		t.Errorf("totals %+v", in.Totals)
	}
}

func TestSliceThroughTheServerKeepsACursorAcrossPolicies(t *testing.T) {
	s, c, _ := newServer(t)
	ctx := context.Background()
	req := wire.WarmSliceRequest{Token: "run-1", InstanceID: 1, Port: 5432, DeadlineMillis: 5000, Databases: refsN(1),
		Limits: wire.WarmLimits{ChunkBlocks: 8, ChunkTargetMillis: 100000, StatementTimeoutMs: 5000, LockTimeoutMs: 500}}
	// A stop acts on the slices that run and is forgotten when they end: a stop that arrives while no slice runs changes nothing for the next one (the
	// leader does not send a slice once it has decided to stop).
	s.Stop(wire.WarmStopRequest{Token: "run-1"})
	s.Stop(wire.WarmStopRequest{All: true})
	r := s.Slice(ctx, req)
	if r.Outcome != "done" || r.Chunks == 0 || r.BlocksPassed == 0 || r.Relations != 2 {
		t.Fatalf("slice: %+v", r)
	}
	if len(r.Outcomes) != 2 || r.Outcomes[0].Outcome != "done" || r.Outcomes[0].BlocksTotal == 0 || r.Outcomes[0].BlocksRead != r.Outcomes[0].BlocksTotal || r.Outcomes[0].Relation == "" {
		t.Errorf("outcomes: %+v", r.Outcomes)
	}
	// Two policies, the deadline allows only a little: the cursor names the policy it stopped in and the next call goes on from it.
	req.Databases = refs()
	req.Limits.ChunkBlocks = 1
	n := 0
	for r.Outcome != "done" || n == 0 {
		n++
		if n > 200 {
			t.Fatal("the sequence does not end")
		}
		req.DeadlineMillis = 50
		r = s.Slice(ctx, req)
		if r.Outcome == "failed" {
			t.Fatalf("failed: %+v", r)
		}
		if r.Outcome != "done" {
			req.Cursor = &r.Cursor
		}
	}
	// The unknown table is skipped, the others are warmed: the residency shows both tables in the pool.
	var inPool int64
	if err := c.QueryRow(ctx, `SELECT count(*) FROM kingres_warmup.pg_buffercache b WHERE b.relfilenode IN (pg_relation_filenode('public.a'::regclass), pg_relation_filenode('public.b'::regclass)) AND b.relforknumber = 0`).Scan(&inPool); err != nil || inPool == 0 {
		t.Errorf("in the pool: %d %v", inPool, err)
	}
	if r2 := s.Slice(ctx, wire.WarmSliceRequest{InstanceID: 2, Port: 1}); r2.Code != "instance_unknown" {
		t.Errorf("an unknown instance: %+v", r2)
	}
}

// A call that cannot get its session within its wait answers busy; the stop is never busy and ends the slice that holds the session.
func TestTheServerAnswersBusyAndTheStopIsNever(t *testing.T) {
	s, c, fi := newServer(t)
	ctx := context.Background()
	blocker := fi.in.Connect(t, "warm")
	tx, err := blocker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE public.a IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	_ = c
	req := wire.WarmSliceRequest{Token: "busy", InstanceID: 1, Port: 5432, DeadlineMillis: 5000, Databases: refsN(1),
		Limits: wire.WarmLimits{ChunkBlocks: 4, ChunkTargetMillis: 100, StatementTimeoutMs: 5000, LockTimeoutMs: 2000}}
	first := make(chan wire.WarmSliceResponse, 1)
	go func() { first <- s.Slice(ctx, req) }()
	time.Sleep(300 * time.Millisecond) // the first slice holds the chunk session and waits for the lock
	t0 := time.Now()
	r := s.Slice(ctx, req)
	if r.Code != "warmup_busy" || time.Since(t0) > time.Second {
		t.Errorf("a second slice on the instance: %+v after %v", r, time.Since(t0))
	}
	t1 := time.Now()
	s.Stop(wire.WarmStopRequest{Token: "busy"})
	if time.Since(t1) > 100*time.Millisecond {
		t.Error("the stop waited")
	}
	_ = tx.Rollback(ctx)
	select {
	case r1 := <-first:
		if r1.Outcome != "gaveWay" && r1.Outcome != "locked" && r1.Outcome != "done" {
			t.Errorf("the first slice: %+v", r1)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the first slice did not end")
	}
}

// The trust check is made by every call: untrusted means no chunk and the code in the answer.
func TestTheServerRefusesAnUntrustedExtension(t *testing.T) {
	s, c, _ := newServer(t)
	ctx := context.Background()
	exec(t, c, "DROP EXTENSION pg_buffercache")
	exec(t, c, "DROP EXTENSION pg_prewarm")
	res := s.Inspect(ctx, wire.WarmInspectRequest{Databases: refsN(2)})
	for _, p := range res.Instances[0].Policies {
		if p.State != "failed" || p.Code != "extension_missing" {
			t.Errorf("inspect: %+v", p)
		}
	}
	r := s.Slice(ctx, wire.WarmSliceRequest{Token: "y", InstanceID: 1, Port: 5432, DeadlineMillis: 100, Databases: refsN(1), Limits: wire.WarmLimits{ChunkBlocks: 4, ChunkTargetMillis: 100}})
	if r.Outcome != "failed" || r.Code != "extension_missing" || r.Chunks != 0 {
		t.Errorf("slice: %+v", r)
	}
}

// The light probe of the keeper's tick reads the start time of the postmaster, the state of recovery and whether an autoprewarm backend runs, with no
// table named; the settings come with it (the floor of the readings needs shared_buffers).
func TestProbeReadsTheStartAndTheState(t *testing.T) {
	s, _, _ := newServer(t)
	res := s.Inspect(context.Background(), wire.WarmInspectRequest{Probe: true, ReadingDatabase: "warm"})
	in := res.Instances[0]
	if in.Error != "" || in.PostmasterStart == "" || in.InRecovery || in.AutoprewarmRunning || in.Settings["shared_buffers"].Setting == "" || len(in.Policies) != 0 {
		t.Fatalf("probe %+v", in)
	}
	start, err := time.Parse(time.RFC3339, in.PostmasterStart)
	if err != nil || time.Since(start) < 0 || time.Since(start) > time.Hour {
		t.Errorf("start %q %v", in.PostmasterStart, err)
	}
	// Without the probe flag nothing of it is read (an inspect for the page costs no more than before).
	if p := s.Inspect(context.Background(), wire.WarmInspectRequest{Databases: refsN(1)}).Instances[0]; p.PostmasterStart != "" {
		t.Errorf("start read without the probe: %q", p.PostmasterStart)
	}
}

// R7, the trigger of the loss check (M32): the baseline is taken at an exact reading; the blocks read from disk by any session since then, as a share of
// the expected blocks of the policy, make LossDue true above the percentage. The figure itself never leaves the server.
func TestLossTriggerFollowsTheBlocksReadSinceTheBaseline(t *testing.T) {
	s, c, _ := newServer(t)
	ctx := context.Background()
	one := refsN(2)[0:1]
	one[0].Policies = one[0].Policies[1:2] // table b alone
	read := wire.WarmInspectRequest{Databases: one, Exact: true, ReadBuffers: true, ReadingDatabase: "warm"}
	loss := wire.WarmInspectRequest{Databases: one, Exact: true, LossPercent: 5}
	due := func() bool {
		return s.Inspect(ctx, loss).Instances[0].Policies[0].LossDue
	}
	if due() {
		t.Fatalf("no baseline yet: the first look takes it and is not due")
	}
	s.Inspect(ctx, read) // the exact reading takes the baseline
	if due() {
		t.Fatalf("nothing was read since the baseline")
	}
	// Evict the table from the pool and read it all: its blocks come from outside the shared buffers.
	exec(t, c, `SELECT kingres_warmup.pg_buffercache_evict(bufferid) FROM kingres_warmup.pg_buffercache WHERE relfilenode = pg_relation_filenode('public.b'::regclass)`)
	exec(t, c, `SELECT count(*) FROM public.b`)
	exec(t, c, `SELECT pg_stat_force_next_flush()`)
	exec(t, c, `SELECT 1`)
	deadline := time.Now().Add(10 * time.Second)
	for !due() && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	if !due() {
		t.Fatalf("a table read back from disk must bring the next exact reading forward")
	}
	// A new exact reading takes a new baseline, so the keeper's own reads never count.
	s.Inspect(ctx, read)
	if due() {
		t.Errorf("the baseline was not taken again at the reading")
	}
	// Without LossPercent nothing is asked.
	if s.Inspect(ctx, wire.WarmInspectRequest{Databases: one, Exact: true}).Instances[0].Policies[0].LossDue {
		t.Errorf("LossDue set without a request")
	}
}
