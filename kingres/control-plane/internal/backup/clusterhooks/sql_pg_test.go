// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterhooks

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

func exec(t *testing.T, c *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// The sequences of every user database of an instance are read (the ones that were used), raised with setval to what a restore asks for, never lowered, and a sequence that
// the restored database does not have is skipped.
func TestTheSequencesOfEveryUserDatabaseAreReadAndRaisedAndNeverLowered(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	admin := in.Connect(t, "postgres")
	for _, d := range []string{"shop", "blog", "kingres_system"} {
		exec(t, admin, "CREATE DATABASE "+d)
	}
	shop, blog, sys := in.Connect(t, "shop"), in.Connect(t, "blog"), in.Connect(t, "kingres_system")
	exec(t, shop, `CREATE SEQUENCE orders_id_seq; CREATE SCHEMA "Mixed Case"; CREATE SEQUENCE "Mixed Case"."odd ""name"; CREATE SEQUENCE never_used_seq`)
	exec(t, shop, `SELECT nextval('orders_id_seq') FROM generate_series(1, 7)`)
	exec(t, shop, `SELECT nextval('"Mixed Case"."odd ""name"'); SELECT setval('orders_id_seq', 7)`)
	exec(t, blog, `CREATE SEQUENCE posts_id_seq START 500; SELECT nextval('posts_id_seq')`)
	exec(t, sys, `CREATE SEQUENCE hidden_seq; SELECT nextval('hidden_seq')`)
	dial := func(ctx context.Context, db string) (*pgx.Conn, error) { return pgx.Connect(ctx, in.DSN(db)) }

	got, err := ReadSequences(ctx, dial)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"blog.public.posts_id_seq": 500, "shop.public.orders_id_seq": 7, `shop.Mixed Case.odd "name`: 1}
	if len(got) != len(want) {
		t.Fatalf("read %+v: the system database and a sequence that was never used must not be there", got)
	}
	for _, s := range got {
		if want[s.Database+"."+s.Schema+"."+s.Name] != s.Value {
			t.Errorf("%+v", s)
		}
	}

	// raise: one ahead, one that is already ahead of the ask, one that does not exist
	err = RaiseSequences(ctx, dial, []Sequence{
		{Database: "shop", Schema: "public", Name: "orders_id_seq", Value: 1750},
		{Database: "shop", Schema: "Mixed Case", Name: `odd "name`, Value: 0},
		{Database: "blog", Schema: "public", Name: "posts_id_seq", Value: 400},
		{Database: "blog", Schema: "public", Name: "made_after_the_point_seq", Value: 9000},
	})
	if err != nil {
		t.Fatal(err)
	}
	var next int64
	if err := shop.QueryRow(ctx, `SELECT nextval('orders_id_seq')`).Scan(&next); err != nil || next != 1751 {
		t.Fatalf("the next value of the raised sequence is %d: %v", next, err)
	}
	if err := shop.QueryRow(ctx, `SELECT nextval('"Mixed Case"."odd ""name"')`).Scan(&next); err != nil || next != 2 {
		t.Fatalf("a sequence that is ahead of the ask was lowered: %d %v", next, err)
	}
	if err := blog.QueryRow(ctx, `SELECT nextval('posts_id_seq')`).Scan(&next); err != nil || next != 501 {
		t.Fatalf("a sequence that is ahead of the ask was lowered: %d %v", next, err)
	}
}

// The restored system database is made to fit the new reality: the unfinished tasks are ended with superseded_by_restore, the schedules go to the future, the restore is
// recorded under the id that was announced, and the step is repeatable.
func TestTheRestoredSystemDatabaseEndsTheTasksOfThePastAndRecordsTheRestore(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	for i, row := range [][2]string{{"pending", "certificate.renew"}, {"running", "ledger.verify"}, {"paused", "standby.reconcile"}, {"done", "ledger.verify"}, {"failed", "ledger.verify"}} {
		exec(t, sys, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by) VALUES ($1, $2, 'server', $3, 'alice')`, row[1], row[0], string(rune('a'+i)))
	}
	past := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	exec(t, sys, `INSERT INTO kingres_cp.backup_schedule (name, enabled, cron, timezone, kind, next_run_at, actor) VALUES ('nightly', true, '0 2 * * *', 'UTC', 'full', $1, 't'), ('off', false, '0 3 * * *', 'UTC', 'full', $1, 't')`, past)
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	rc := ReconcileInput{RestoreID: 41, Kind: "cluster", Target: json.RawMessage(`{"type":"restorePoint"}`), Plan: json.RawMessage(`{"digest":"d"}`), Digest: "d", Actor: "alice", Now: now}
	res, err := Reconcile(ctx, sys, rc)
	if err != nil || res.TasksEnded != 3 || res.SchedulesMoved != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	var open int
	var code string
	if err := sys.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state IN ('pending', 'running', 'paused')), max(error->>'code') FROM kingres_cp.task`).Scan(&open, &code); err != nil || open != 0 || code != Superseded {
		t.Fatalf("%d %q %v", open, code, err)
	}
	var next time.Time
	if err := sys.QueryRow(ctx, `SELECT next_run_at FROM kingres_cp.backup_schedule WHERE name = 'nightly'`).Scan(&next); err != nil || !next.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("the schedule: %v %v", next, err)
	}
	if err := sys.QueryRow(ctx, `SELECT next_run_at FROM kingres_cp.backup_schedule WHERE name = 'off'`).Scan(&next); err != nil || !next.Equal(past) {
		t.Fatalf("a schedule that is off was moved: %v", next)
	}
	row, err := catalog.GetRestore(ctx, sys, 41)
	if err != nil || row.Kind != "cluster" || row.State != "running" || row.Actor != "alice" || !strings.Contains(string(row.Plan), `"d"`) {
		t.Fatalf("%+v %v", row, err)
	}
	// repeatable: the row is not made twice and nothing else changes; a restore made later takes a number above this one
	if res, err = Reconcile(ctx, sys, rc); err != nil || res.TasksEnded != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	next2, err := catalog.CreateRestore(ctx, sys, "table", map[string]any{}, map[string]any{}, "x", "bob")
	if err != nil || next2.ID <= 41 {
		t.Fatalf("a later restore got id %d: %v", next2.ID, err)
	}
}
