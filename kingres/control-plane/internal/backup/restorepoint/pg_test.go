// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restorepoint_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorepoint"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

type env struct {
	in  *pgtest.Instance
	sys *pgx.Conn
}

func newEnv(t *testing.T) *env {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	e := &env{in: in, sys: in.Connect(t, sysdb.Database)}
	if _, err := sysdb.Migrate(ctx, e.sys); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) gate(capSecs int) *restorepoint.PgGate {
	return &restorepoint.PgGate{
		Connect:    func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, e.in.DSN(sysdb.Database)) },
		CapSeconds: func(context.Context, *pgx.Conn) (int, error) { return capSecs, nil },
	}
}

// One caller at a time raises the barrier; the pause of the cluster is capped per minute and only the last minute counts (design 11.2a).
func TestTheGateAdmitsOneCallerAndCapsThePausePerMinute(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	g := e.gate(15)

	rel1, err := g.Enter(ctx, "backup.restorepoint", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// a second caller at once is refused and holds nothing
	if _, err := g.Enter(ctx, "phase 23", 10*time.Second); !errors.Is(err, restorepoint.ErrGateBusy) {
		t.Fatalf("a second caller: %v", err)
	}
	if err := rel1(ctx, 4200*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	var caller string
	var ms int64
	if err := e.sys.QueryRow(ctx, `SELECT caller, held_ms FROM kingres_cp.backup_barrier_hold`).Scan(&caller, &ms); err != nil || caller != "backup.restorepoint" || ms != 4200 {
		t.Fatalf("the hold was not recorded: %q %d %v", caller, ms, err)
	}
	// the lock is free again
	rel2, err := g.Enter(ctx, "phase 24", 10*time.Second)
	if err != nil {
		t.Fatalf("after the release: %v", err)
	}
	if err := rel2(ctx, 10900*time.Millisecond); err != nil { // 4.2 + 10.9 = 15.1 seconds in the last minute: the cap of 15 is used up
		t.Fatal(err)
	}
	if _, err := g.Enter(ctx, "backup.restorepoint", 10*time.Second); !errors.Is(err, restorepoint.ErrGateCapped) {
		t.Fatalf("over the cap: %v", err)
	}
	// a refusal by the cap releases the lock (the next caller learns the cap, not "busy")
	if _, err := g.Enter(ctx, "backup.restorepoint", 10*time.Second); !errors.Is(err, restorepoint.ErrGateCapped) {
		t.Fatalf("the lock was kept by a caller that was capped: %v", err)
	}
	// a higher cap lets it in; holds older than a minute do not count
	if rel, err := e.gate(30).Enter(ctx, "x", time.Second); err != nil {
		t.Fatalf("cap 30: %v", err)
	} else {
		_ = rel(ctx, 0)
	}
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_barrier_hold SET raised_at = now() - interval '2 minutes'`); err != nil {
		t.Fatal(err)
	}
	if rel, err := g.Enter(ctx, "backup.restorepoint", time.Second); err != nil {
		t.Fatalf("old holds were counted: %v", err)
	} else {
		_ = rel(ctx, 0)
	}
	// rows older than a day are removed at the next release
	if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.backup_barrier_hold (caller, raised_at, held_ms) VALUES ('old', now() - interval '3 days', 10)`); err != nil {
		t.Fatal(err)
	}
	rel, err := g.Enter(ctx, "backup.restorepoint", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = rel(ctx, 0)
	var n int
	if err := e.sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.backup_barrier_hold WHERE caller = 'old'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a hold of three days ago is still there: %d %v", n, err)
	}
}

// An allowance that cannot be read stops new callers and closes nothing (R1's rule for an unreadable switch): the lock is not kept.
func TestAnUnreadableAllowanceStopsTheCallerAndKeepsNoLock(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	bad := e.gate(15)
	bad.CapSeconds = func(context.Context, *pgx.Conn) (int, error) { return 0, errors.New("the document is damaged") }
	if _, err := bad.Enter(ctx, "x", time.Second); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Fatalf("%v", err)
	}
	rel, err := e.gate(15).Enter(ctx, "x", time.Second)
	if err != nil {
		t.Fatalf("the lock was kept: %v", err)
	}
	_ = rel(ctx, 0)
}

// stubExtension is the part of the sharding extension that a session reads and calls, with the names, the columns and the types of kingres_shard 0.10 (map_version,
// bucket_move_status, create_restore_point and internal_exec_scalar), on one node. The whole extension is not made here: the cluster test of the phase takes a restore point
// over a real cluster.
const stubExtension = `
CREATE SCHEMA kingres;
CREATE TABLE kingres.map_version (version bigint NOT NULL);
INSERT INTO kingres.map_version VALUES (5);
CREATE TABLE kingres.bucket_move (move_id bigint GENERATED ALWAYS AS IDENTITY, phase text NOT NULL, detail text);
CREATE VIEW kingres.bucket_move_status AS SELECT move_id, phase FROM kingres.bucket_move;
CREATE FUNCTION kingres.internal_exec_scalar(p_node int, p_sql text, p_timeout_ms int DEFAULT NULL) RETURNS text LANGUAGE plpgsql AS $$
DECLARE r text; BEGIN EXECUTE p_sql INTO r; RETURN r; END $$;
CREATE FUNCTION kingres.create_restore_point(name text) RETURNS TABLE (node_id int, group_id int, restore_lsn pg_lsn) LANGUAGE plpgsql AS $$
BEGIN
  IF name LIKE 'slow%' THEN PERFORM pg_sleep(5); END IF;
  RETURN QUERY SELECT 1, 0, pg_create_restore_point(name);
END $$;
`

func TestTheSessionAsksTheExtensionWhatItAsksFor(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE shardstub"); err != nil {
		t.Fatal(err)
	}
	c := e.in.Connect(t, "shardstub")
	if _, err := c.Exec(ctx, stubExtension); err != nil {
		t.Fatal(err)
	}
	s := restorepoint.PgSession{C: c}
	if v, err := s.MapVersion(ctx); err != nil || v != 5 {
		t.Fatalf("%d %v", v, err)
	}
	// only the moves that are not over
	if _, err := c.Exec(ctx, `INSERT INTO kingres.bucket_move (phase) VALUES ('copying'), ('done'), ('switching'), ('failed'), ('cancelled'), ('cleaning')`); err != nil {
		t.Fatal(err)
	}
	moves, err := s.Moves(ctx)
	if err != nil || len(moves) != 3 || moves[0].Phase != "copying" || moves[1].Phase != "switching" || moves[2].Phase != "cleaning" {
		t.Fatalf("%+v %v", moves, err)
	}
	nodes, err := s.Create(ctx, "kingres-rp-test-1", 10*time.Second)
	if err != nil || len(nodes) != 1 || nodes[0].NodeID != 1 || nodes[0].GroupID != 0 || !strings.Contains(nodes[0].RestoreLSN, "/") {
		t.Fatalf("%+v %v", nodes, err)
	}
	f, err := s.Facts(ctx, 1)
	if err != nil || f.Timeline < 1 || f.Prepared != 0 {
		t.Fatalf("%+v %v", f, err)
	}
	if err := s.SwitchWAL(ctx, 1); err != nil {
		t.Fatal(err)
	}
	// the budget is a statement timeout: a call that takes longer ends, and the session is usable afterwards (the barrier falls with its session)
	start := time.Now()
	if _, err := s.Create(ctx, "slow-point", time.Second); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("a call over its budget: %v", err)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("the budget was not applied: %s", time.Since(start))
	}
	if v, err := s.MapVersion(ctx); err != nil || v != 5 {
		t.Fatalf("the session is unusable after the timeout: %v", err)
	}
}

// The record of a point lies in the repository first and in the system database as a cache of it; a rebuild of the catalogue brings the rows back, marks a point whose
// object is gone expired and keeps a failed point as failed.
func TestAPointIsRecordedInTheRepositoryAndTheCatalogueCanBeRebuiltFromIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	row, err := catalog.CreateRepository(ctx, e.sys, "main", "directory", []byte(`{"directory":"/x"}`), nil, "c1", "t")
	if err != nil {
		t.Fatal(err)
	}
	store := repo.NewMemStore()
	rec := restorepoint.DBRecorder{Sys: func(ctx context.Context, f func(*pgx.Conn) error) error { return f(e.sys) }, Store: store, RepositoryID: row.ID, Actor: "t"}
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	good := restorepoint.Point{Name: "kingres-rp-c1-a", TakenAt: at, Trigger: "beforeRun", MapVersion: 9, State: "taken",
		Nodes: []restorepoint.Node{{NodeID: 1, GroupID: 0, RestoreLSN: "0/4000028", Timeline: 1, WALArrived: true}}, Moves: []restorepoint.Move{{ID: 3, Phase: "copying"}}, Prepared: map[int]int{1: 2}}
	bad := restorepoint.Point{Name: "kingres-rp-c1-b", TakenAt: at.Add(time.Minute), Trigger: "manual", State: "failed", Detail: "the WAL did not arrive",
		Nodes: []restorepoint.Node{{NodeID: 1, GroupID: 0, RestoreLSN: "0/5000028", Timeline: 1}}, Prepared: map[int]int{}}
	gone := restorepoint.Point{Name: "kingres-rp-c1-c", TakenAt: at.Add(2 * time.Minute), Trigger: "afterRun", State: "taken", Prepared: map[int]int{}, Nodes: []restorepoint.Node{}}
	for _, p := range []restorepoint.Point{good, bad} {
		if err := rec.Record(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// a point whose catalogue object was never written (or was lost) exists only as a row
	if _, err := catalog.UpsertRestorePoint(ctx, e.sys, catalog.RestorePoint{Name: gone.Name, TakenAt: gone.TakenAt, Trigger: gone.Trigger, State: "taken", RepositoryID: &row.ID, Nodes: []byte(`[]`)}, "t"); err != nil {
		t.Fatal(err)
	}
	objs, err := repo.ReadCatalog(ctx, store)
	if err != nil || len(objs) != 2 || objs[0].Kind != "restorepoint" {
		t.Fatalf("%+v %v", objs, err)
	}
	// the cache is lost; the rebuild reads the repository
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_restore_point SET state = 'taken', map_version = NULL, nodes = '[]'::jsonb WHERE name = $1`, good.Name); err != nil {
		t.Fatal(err)
	}
	res, err := catalog.Rebuild(ctx, e.sys, row.ID, store, "t")
	if err != nil || res.RestorePoints != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	pts, err := catalog.ListRestorePoints(ctx, e.sys)
	if err != nil || len(pts) != 3 {
		t.Fatalf("%+v %v", pts, err)
	}
	byName := map[string]catalog.RestorePoint{}
	for _, p := range pts {
		byName[p.Name] = p
	}
	g := byName[good.Name]
	if g.State != "taken" || g.MapVersion == nil || *g.MapVersion != 9 || !strings.Contains(string(g.Nodes), "0/4000028") || !strings.Contains(string(g.Moves), "copying") || !strings.Contains(strings.ReplaceAll(string(g.Prepared), " ", ""), `"1":2`) {
		t.Fatalf("the rebuilt point: %+v %s", g, g.Nodes)
	}
	if byName[bad.Name].State != "failed" || byName[gone.Name].State != "expired" {
		t.Fatalf("a failed point stays failed and one with no object is expired: %q %q", byName[bad.Name].State, byName[gone.Name].State)
	}
	// newest first
	if pts[0].Name != gone.Name {
		t.Fatalf("%v", pts[0].Name)
	}
}
