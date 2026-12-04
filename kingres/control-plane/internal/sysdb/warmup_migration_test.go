// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package sysdb_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// migratedDB returns a system database with every embedded migration applied.
func migratedDB(t *testing.T) *pgx.Conn {
	t.Helper()
	c := newDB(t)
	if _, err := sysdb.Migrate(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	return c
}

// addTask inserts a task; the returned error is the one the database raised.
func addTask(c *pgx.Conn, kind, state, subjectType, subjectID, input string) error {
	_, err := c.Exec(context.Background(), `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, created_by)
		VALUES ($1, $2, $3, $4, $5::jsonb, 'test')`, kind, state, subjectType, subjectID, input)
	return err
}

func sqlstate(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	if err == nil {
		return ""
	}
	return "other: " + err.Error()
}

func clearTasks(t *testing.T, c *pgx.Conn) {
	t.Helper()
	if _, err := c.Exec(context.Background(), `DELETE FROM kingres_cp.task`); err != nil {
		t.Fatal(err)
	}
}

// The tables of phase 20 exist after the migration, with the constraints of the design, and a second run changes nothing.
func TestWarmupMigrationCreatesTheTables(t *testing.T) {
	c := migratedDB(t)
	ctx := context.Background()
	for _, tbl := range []string{"warm_policy", "warm_observed", "warm_instance", "warm_database", "warm_server_setting", "warm_run", "warm_run_item", "warm_run_relation"} {
		if !scalar[bool](t, c, "SELECT to_regclass($1) IS NOT NULL", "kingres_cp."+tbl) {
			t.Errorf("table %s is missing", tbl)
		}
	}
	// A policy: the defaults of the design, the unique name, the ranges.
	ins := `INSERT INTO kingres_cp.warm_policy (database_name, schema_name, table_name, bound_database_oid, bound_table_oid, bound_relkind, bound_signature, bound_by, created_by, updated_by, priority, target_percent)
		VALUES ('shop', 'public', $1, 1, 2, 'r', 'sig', 'admin', 'admin', 'admin', $2, $3)`
	if _, err := c.Exec(ctx, ins, "orders", 100, 95); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, ins, "orders", 100, 95); sqlstate(err) != "23505" {
		t.Errorf("a second policy for one table: %v", err)
	}
	if _, err := c.Exec(ctx, ins, "a", 0, 95); sqlstate(err) != "23514" {
		t.Errorf("priority 0 was accepted: %v", err)
	}
	if _, err := c.Exec(ctx, ins, "b", 100, 49); sqlstate(err) != "23514" {
		t.Errorf("a target of 49 percent was accepted: %v", err)
	}
	var enabled, indexes, toast bool
	var binding string
	if err := c.QueryRow(ctx, `SELECT enabled, warm_indexes, warm_toast, binding FROM kingres_cp.warm_policy WHERE table_name = 'orders'`).Scan(&enabled, &indexes, &toast, &binding); err != nil {
		t.Fatal(err)
	}
	if !enabled || !indexes || toast || binding != "ok" {
		t.Errorf("defaults: enabled %v indexes %v toast %v binding %s", enabled, indexes, toast, binding)
	}
	// What the keeper saw goes with the policy.
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.warm_observed (policy_id, server_id, instance_id, role, state) SELECT id, 's1', 1, 'primary', 'warm' FROM kingres_cp.warm_policy`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.warm_observed (policy_id, server_id, instance_id, role, state) SELECT id, 's1', 2, 'primary', 'hot' FROM kingres_cp.warm_policy`); sqlstate(err) != "23514" {
		t.Errorf("an unknown state was accepted: %v", err)
	}
	if _, err := c.Exec(ctx, `DELETE FROM kingres_cp.warm_policy`); err != nil {
		t.Fatal(err)
	}
	if n := scalar[int](t, c, `SELECT count(*) FROM kingres_cp.warm_observed`); n != 0 {
		t.Errorf("%d observed rows survive their policy", n)
	}
	// A run, its item and its relation rows; the relation rows go with the item.
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.warm_run (scope, state, started_by) VALUES ('{}', 'running', 'ops')`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.warm_run_item (run_id, server_id, instance_id, state) SELECT id, 's1', 1, 'running' FROM kingres_cp.warm_run`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.warm_run_relation (run_id, server_id, instance_id, ordinal, relation, kind, blocks_total, blocks_read, millis, outcome)
		SELECT id, 's1', 1, 1, 'public.orders', 'heap', 10, 10, 5, 'done' FROM kingres_cp.warm_run`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `DELETE FROM kingres_cp.warm_run`); err != nil {
		t.Fatal(err)
	}
	if n := scalar[int](t, c, `SELECT count(*) FROM kingres_cp.warm_run_relation`); n != 0 {
		t.Errorf("%d relation rows survive their run", n)
	}
	// The migration does not replace the shared exclusion functions: the preload function is still the one of 0046.
	if !scalar[bool](t, c, `SELECT prosrc LIKE '%preload.update%' AND prosrc NOT LIKE '%wal.move%' FROM pg_proc WHERE proname = 'task_exclusion_preload'`) {
		t.Error("task_exclusion_preload was changed by the migration of phase 20")
	}
	if scalar[bool](t, c, `SELECT prosrc LIKE '%wal.move%' FROM pg_proc WHERE proname = 'task_exclusion'`) {
		t.Error("task_exclusion was changed by the migration of phase 20")
	}
}

type exclusionCase struct {
	name string
	// the tasks that exist first (kind, state, subject type, subject id, input)
	have [][5]string
	// the task that is added, and the SQLSTATE the database must answer with ("" is accepted)
	add  [5]string
	want string
}

func runExclusionCases(t *testing.T, c *pgx.Conn, cases []exclusionCase) {
	t.Helper()
	for _, tc := range cases {
		clearTasks(t, c)
		for _, h := range tc.have {
			if err := addTask(c, h[0], h[1], h[2], h[3], orEmpty(h[4])); err != nil {
				t.Fatalf("%s: setting up %v: %v", tc.name, h, err)
			}
		}
		err := addTask(c, tc.add[0], tc.add[1], tc.add[2], tc.add[3], orEmpty(tc.add[4]))
		if got := sqlstate(err); got != tc.want {
			t.Errorf("%s: adding %v answered %q, want %q", tc.name, tc.add, got, tc.want)
		}
	}
}

func orEmpty(s string) string {
	if s == "" {
		return "{}"
	}
	return s
}

// The rules of phase 20 on a system database that has no kingres.node (a cluster whose catalogue is not there yet): every
// rule that names a server treats every move and every instance task as the same server.
func TestWarmupExclusionWithoutTheNodeCatalogue(t *testing.T) {
	c := migratedDB(t)
	runExclusionCases(t, c, []exclusionCase{
		{"a move is accepted on an idle cluster", nil, [5]string{"wal.move", "pending", "walmove", "s1"}, ""},
		{"a move against a failover", [][5]string{{"server.failover", "running", "server", "s2", ""}}, [5]string{"wal.move", "pending", "walmove", "s1"}, "KX004"},
		{"a move against a restore of the preferred primaries", [][5]string{{"replication.restorePreferredPrimaries", "paused", "cluster", "x", ""}}, [5]string{"wal.move", "pending", "walmove", "s1"}, "KX004"},
		{"a failover against a running move", [][5]string{{"wal.move", "running", "walmove", "s1", ""}}, [5]string{"server.failover", "pending", "server", "s2", ""}, "KX005"},
		{"a restore against a pending move", [][5]string{{"wal.move", "pending", "walmove", "s1", ""}}, [5]string{"replication.restorePreferredPrimaries", "pending", "cluster", "x", ""}, "KX005"},
		{"a paused move does not hold a failover", [][5]string{{"wal.move", "paused", "walmove", "s1", ""}}, [5]string{"server.failover", "pending", "server", "s2", ""}, ""},
		{"a move against a running instance stop", [][5]string{{"instance.stop", "running", "instance", "7", ""}}, [5]string{"wal.move", "pending", "walmove", "s1"}, "KX012"},
		{"an instance restart against a running move", [][5]string{{"wal.move", "running", "walmove", "s1", ""}}, [5]string{"instance.restart", "pending", "instance", "7", ""}, "KX012"},
		{"an instance start against a paused move", [][5]string{{"wal.move", "paused", "walmove", "s1", ""}}, [5]string{"instance.start", "pending", "instance", "7", ""}, ""},
		{"a move against the removal of its server", [][5]string{{"server.remove", "running", "server", "s1", ""}}, [5]string{"wal.move", "pending", "walmove", "s1"}, "KX012"},
		{"a move against the removal of another server", [][5]string{{"server.remove", "running", "server", "s2", ""}}, [5]string{"wal.move", "pending", "walmove", "s1"}, ""},
		{"the removal of the server against a running move", [][5]string{{"wal.move", "running", "walmove", "s1", ""}}, [5]string{"server.leave", "pending", "server", "s1", ""}, "KX012"},
		{"the removal of another server against a move", [][5]string{{"wal.move", "running", "walmove", "s1", ""}}, [5]string{"server.remove", "pending", "server", "s2", ""}, ""},
		{"a move against a rebalance", [][5]string{{"rebalance", "running", "cluster", "rebalance", ""}}, [5]string{"wal.move", "pending", "walmove", "s1"}, "KX002"},
		{"a move against a schema move", [][5]string{{"schema.move", "pending", "schema", "shop.a", ""}}, [5]string{"wal.move", "pending", "walmove", "s1"}, "KX002"},
		{"a rebalance against a move", [][5]string{{"wal.move", "running", "walmove", "s1", ""}}, [5]string{"rebalance", "pending", "cluster", "rebalance", ""}, "KX001"},
		{"a bucket split against a move", [][5]string{{"wal.move", "pending", "walmove", "s1", ""}}, [5]string{"bucket.split", "pending", "table", "shop.t", ""}, "KX001"},
		{"a move against a preload change", [][5]string{{"preload.update", "paused", "cluster", "preload", ""}}, [5]string{"wal.move", "pending", "walmove", "s1"}, "KX008"},
		{"a preload change against a move", [][5]string{{"wal.move", "paused", "walmove", "s1", ""}}, [5]string{"preload.update", "pending", "cluster", "preload", ""}, "KX009"},
		{"a memory apply against a preload change", [][5]string{{"preload.check", "running", "cluster", "preload", ""}}, [5]string{"memory.apply", "pending", "memory", "apply", ""}, "KX008"},
		{"a preload change against a memory apply", [][5]string{{"memory.apply", "running", "memory", "apply", ""}}, [5]string{"preload.update", "pending", "cluster", "preload", ""}, "KX009"},
		{"a move against an unfinished upgrade", [][5]string{{"cluster.upgrade", "paused", "cluster", "upgrade", ""}}, [5]string{"wal.move", "pending", "walmove", "s1"}, "KX012"},
		{"a staged memory apply against an unfinished upgrade", [][5]string{{"cluster.upgrade", "paused", "cluster", "upgrade", ""}}, [5]string{"memory.apply", "pending", "memory", "apply", `{"mode":"stage"}`}, "KX012"},
		{"a revert against an unfinished upgrade", [][5]string{{"cluster.upgrade", "paused", "cluster", "upgrade", ""}}, [5]string{"memory.apply", "pending", "memory", "apply", `{"mode":"revert"}`}, ""},
		{"an install against an unfinished upgrade", [][5]string{{"cluster.upgrade", "running", "cluster", "upgrade", ""}}, [5]string{"warmup.install", "pending", "warmup", "database:shop", ""}, "KX012"},
		{"an upgrade against a running move", [][5]string{{"wal.move", "running", "walmove", "s1", ""}}, [5]string{"cluster.upgrade", "pending", "cluster", "upgrade", ""}, "KX012"},
		{"an upgrade against a paused move", [][5]string{{"wal.move", "paused", "walmove", "s1", ""}}, [5]string{"cluster.upgrade", "pending", "cluster", "upgrade", ""}, ""},
		{"a manual run takes part in no rule", [][5]string{{"wal.move", "running", "walmove", "s1", ""}, {"memory.apply", "running", "memory", "apply", ""}}, [5]string{"memory.run", "pending", "warmup", "run", ""}, ""},
		{"a finished move refuses nothing", [][5]string{{"wal.move", "done", "walmove", "s1", ""}}, [5]string{"rebalance", "pending", "cluster", "rebalance", ""}, ""},
	})
}

// The same rules where they name a server: with a catalogue of nodes, a move is refused by a failover of the groups it has an
// instance in, and an instance task is refused only for the server of the move.
func TestWarmupExclusionWithTheNodeCatalogue(t *testing.T) {
	c := migratedDB(t)
	ctx := context.Background()
	for _, q := range []string{
		`CREATE SCHEMA kingres`,
		`CREATE TABLE kingres.node (node_id int PRIMARY KEY, group_id int NOT NULL, host text NOT NULL, port int NOT NULL, role text NOT NULL)`,
		`INSERT INTO kingres.node VALUES (1, 0, 's1', 5432, 'primary'), (2, 0, 's2', 5432, 'standby'), (3, 1, 's2', 5433, 'primary'), (4, 1, 's3', 5432, 'standby'), (5, 2, 's3', 5433, 'primary'), (6, 2, 's1', 5433, 'standby')`,
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// Groups: 0 on s1 and s2, 1 on s2 and s3, 2 on s3 and s1.
	failoverWithGroup := func(taskKind, subject string, group int, state string) {
		t.Helper()
		var id int64
		if err := c.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by) VALUES ($1, 'running', 'server', $2, 'test') RETURNING id`, taskKind, subject).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.failover_run (task_id, kind, trigger) VALUES ($1, 'failover', 'manual')`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(ctx, `INSERT INTO kingres_cp.failover_group (task_id, group_id, seq, state) VALUES ($1, $2, 1, $3)`, id, group, state); err != nil {
			t.Fatal(err)
		}
	}
	clearTasks(t, c)
	failoverWithGroup("server.failover", "s3", 1, "pending") // group 1 lives on s2 and s3
	if got := sqlstate(addTask(c, "wal.move", "pending", "walmove", "s1", "{}")); got != "" {
		t.Errorf("a move of s1 (groups 0 and 2) was refused by a failover of group 1: %q", got)
	}
	clearTasks(t, c)
	failoverWithGroup("server.failover", "s3", 1, "pending")
	if got := sqlstate(addTask(c, "wal.move", "pending", "walmove", "s2", "{}")); got != "KX004" {
		t.Errorf("a move of s2 (group 1) against a failover of group 1: %q", got)
	}
	clearTasks(t, c)
	failoverWithGroup("server.failover", "s3", 1, "done") // a group that is done holds nothing
	if got := sqlstate(addTask(c, "wal.move", "pending", "walmove", "s2", "{}")); got != "" {
		t.Errorf("a move was refused by a finished group: %q", got)
	}
	// A failover of s3 (groups 1 and 2) against a move of s1 (instance in group 2) and against a move of a server with no instance in them.
	clearTasks(t, c)
	if err := addTask(c, "wal.move", "running", "walmove", "s1", "{}"); err != nil {
		t.Fatal(err)
	}
	if got := sqlstate(addTask(c, "server.failover", "pending", "server", "s3", "{}")); got != "KX005" {
		t.Errorf("a failover of s3 against a move of s1: %q", got)
	}
	// s1 holds groups 0 and 2; a failover of s2 (groups 0 and 1) touches group 0, which s1 shares, so it is refused too.
	if got := sqlstate(addTask(c, "server.failover", "pending", "server", "s2", "{}")); got != "KX005" {
		t.Errorf("a failover of s2 against a move of s1 (they share group 0): %q", got)
	}
	// A failover that names its groups touches only those: s3 holds groups 1 and 2, and s1 (the move) shares only group 2 with it. The cluster test of the
	// move found that a failover of group 2 beside the move of a server was refused because the server of the failover also held group 1 (a standby of the
	// moved server): the trigger looked at every group of the server, not at the groups of the request.
	failoverNamingGroups := func(groups string) string {
		t.Helper()
		clearTasks(t, c)
		if err := addTask(c, "wal.move", "running", "walmove", "s1", "{}"); err != nil {
			t.Fatal(err)
		}
		return sqlstate(addTask(c, "server.failover", "pending", "server", "s3", groups))
	}
	if got := failoverNamingGroups(`{"groups":[1]}`); got != "" {
		t.Errorf("a failover of group 1 of s3 was refused by a move of s1, which has no instance in group 1: %q", got)
	}
	if got := failoverNamingGroups(`{"groups":[2]}`); got != "KX005" {
		t.Errorf("a failover of group 2 of s3 against a move of s1 (an instance in group 2): %q", got)
	}
	if got := failoverNamingGroups(`{"groups":[1,2]}`); got != "KX005" {
		t.Errorf("a failover of groups 1 and 2 of s3 against a move of s1: %q", got)
	}
	clearTasks(t, c)
	if err := addTask(c, "wal.move", "running", "walmove", "s1", "{}"); err != nil {
		t.Fatal(err)
	}
	// Add a fourth server s4 with a group of its own: no overlap with s1.
	if _, err := c.Exec(ctx, `INSERT INTO kingres.node VALUES (7, 3, 's4', 5432, 'primary'), (8, 3, 's5', 5432, 'standby')`); err != nil {
		t.Fatal(err)
	}
	if got := sqlstate(addTask(c, "server.failover", "pending", "server", "s5", "{}")); got != "" {
		t.Errorf("a failover of s5 (group 3) was refused by a move of s1: %q", got)
	}
	// Instance tasks: node 1 is on s1, node 3 on s2.
	clearTasks(t, c)
	if err := addTask(c, "wal.move", "running", "walmove", "s1", "{}"); err != nil {
		t.Fatal(err)
	}
	if got := sqlstate(addTask(c, "instance.restart", "pending", "instance", "1", "{}")); got != "KX012" {
		t.Errorf("a restart of an instance of s1 against a move of s1: %q", got)
	}
	if got := sqlstate(addTask(c, "instance.restart", "pending", "instance", "3", "{}")); got != "" {
		t.Errorf("a restart of an instance of s2 against a move of s1: %q", got)
	}
	clearTasks(t, c)
	if err := addTask(c, "instance.stop", "running", "instance", "3", "{}"); err != nil {
		t.Fatal(err)
	}
	if got := sqlstate(addTask(c, "wal.move", "pending", "walmove", "s1", "{}")); got != "" {
		t.Errorf("a move of s1 against a stop of an instance of s2: %q", got)
	}
	clearTasks(t, c)
	if err := addTask(c, "instance.stop", "running", "instance", "3", "{}"); err != nil {
		t.Fatal(err)
	}
	if got := sqlstate(addTask(c, "wal.move", "pending", "walmove", "s2", "{}")); got != "KX012" {
		t.Errorf("a move of s2 against a stop of an instance of s2: %q", got)
	}
}

// A paused task that is resumed is checked like a new one (the rule holds at the resume too).
func TestWarmupExclusionChecksAResume(t *testing.T) {
	c := migratedDB(t)
	ctx := context.Background()
	if err := addTask(c, "wal.move", "paused", "walmove", "s1", "{}"); err != nil {
		t.Fatal(err)
	}
	if err := addTask(c, "rebalance", "running", "cluster", "rebalance", "{}"); err != nil {
		t.Fatalf("a rebalance beside a paused move: %v", err)
	}
	_, err := c.Exec(ctx, `UPDATE kingres_cp.task SET state = 'running' WHERE kind = 'wal.move'`)
	if got := sqlstate(err); got != "KX002" {
		t.Errorf("the resume of a move beside a rebalance answered %q", got)
	}
	// Finishing a task is never refused.
	if _, err := c.Exec(ctx, `UPDATE kingres_cp.task SET state = 'done' WHERE kind = 'wal.move'`); err != nil {
		t.Errorf("a move could not be finished: %v", err)
	}
}
