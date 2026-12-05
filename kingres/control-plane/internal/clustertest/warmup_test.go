// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Phase 20, Warm-up on real servers. Rule 1 first: while the feature is off it does nothing at all (no extension, no schema, no task, and every gated call
// answers 409 warmup_disabled). Then the whole path an operator takes: the master switch and the manual part, the switch of a database (the task
// warmup.install on every server), the policy of a table, a manual run that reads the table back into the buffers after they were evicted, and the switch off.

// wuCount counts the blocks of a relation in the buffers of this node's instance.
func wuCount(t *testing.T, n *clustertest.Node, db, rel string) int {
	t.Helper()
	conn := n.ServicePG(db)
	var c int
	q := fmt.Sprintf(`SELECT count(*) FROM pg_buffercache b WHERE b.reldatabase = (SELECT oid FROM pg_database WHERE datname = current_database()) AND b.relfilenode = pg_relation_filenode('%s'::regclass)`, rel)
	if err := conn.QueryRow(context.Background(), q).Scan(&c); err != nil {
		t.Fatalf("counting the buffers of %s on node %d: %v", rel, n.Index, err)
	}
	return c
}

func wuScalar(t *testing.T, n *clustertest.Node, db, sql string) string {
	t.Helper()
	var s string
	if err := n.ServicePG(db).QueryRow(context.Background(), sql).Scan(&s); err != nil {
		t.Fatalf("node %d, %s: %v", n.Index, sql, err)
	}
	return s
}

func TestWarmupIsOffByDefaultAndDoesNothing(t *testing.T) {
	c := clustertest.New(t, 1)
	n := c.Leader()
	n.Start()
	n.InitCluster("warm-off")
	ov := n.Expect(200, "GET", "/warmup", nil)
	if ov["enabled"] != false {
		t.Fatalf("Warm-up is on in a new cluster: %v", ov)
	}
	body := n.Expect(202, "POST", "/databases", map[string]any{"name": "wdb"})
	n.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)

	// Every gated call is refused with the same code and starts nothing.
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/warmup/runs", map[string]any{}},
		{"GET", "/warmup/tables", nil},
		{"PUT", "/warmup/databases/wdb", map[string]any{"enabled": true}},
		{"GET", "/warmup/report", nil},
	} {
		st, pr := n.Do(call.method, call.path, call.body, nil)
		if st != 409 || pr["code"] != "warmup_disabled" {
			t.Errorf("%s %s while off: %d %v", call.method, call.path, st, pr)
		}
	}
	// The instance is untouched: no extension of the phase, no schema of the phase.
	if got := wuScalar(t, n, "wdb", `SELECT count(*)::text FROM pg_extension WHERE extname IN ('pg_prewarm','pg_buffercache')`); got != "0" {
		t.Errorf("%s extensions of the phase installed while off", got)
	}
	if got := wuScalar(t, n, "wdb", `SELECT count(*)::text FROM pg_namespace WHERE nspname = 'kingres_warmup'`); got != "0" {
		t.Errorf("the schema of the phase exists while off")
	}
	if tasks := n.Expect(200, "GET", "/tasks?limit=100", nil); strings.Contains(fmt.Sprint(tasks), "warmup.") || strings.Contains(fmt.Sprint(tasks), "memory.run") {
		t.Errorf("a task of the phase exists while off: %v", tasks)
	}
}

func TestWarmupManualRunReadsABackEvictedTable(t *testing.T) {
	c := clustertest.Form(t, 3)
	n := c.Leader()
	body := n.Expect(202, "POST", "/databases", map[string]any{"name": "wdb"})
	n.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	ctx := context.Background()
	admin := n.MustPG(clustertest.AdminUser, clustertest.AdminPass, "wdb")
	for _, q := range []string{
		"CREATE TABLE big (id int PRIMARY KEY, pad text)",
		"INSERT INTO big SELECT g, repeat('x', 200) FROM generate_series(1, 40000) g",
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	// Switch on: the master and the manual part, nothing else. The keeper stays off.
	n.Expect(200, "PATCH", "/warmup/settings", map[string]any{"enabled": true, "manual": map[string]any{"enabled": true}})
	if st, pr := n.Do("GET", "/warmup/tables", nil, nil); st != 409 || pr["code"] != "warmup_disabled" {
		t.Fatalf("the list of warm tables with the keeper off: %d %v", st, pr)
	}
	// A run before the database is switched on is refused.
	if st, pr := n.Do("POST", "/warmup/runs", map[string]any{"tables": []any{map[string]any{"database": "wdb", "schema": "public", "table": "big"}}}, nil); st != 409 {
		t.Fatalf("a run of a database that is not switched on: %d %v", st, pr)
	}

	// The switch of the database installs the extensions on every server.
	sw := n.Expect(202, "PUT", "/warmup/databases/wdb", map[string]any{"enabled": true})
	n.WaitTaskDone(clustertest.TaskID(sw), 6*time.Minute)
	for _, nd := range c.Nodes {
		// pg_prewarm in the database of the policy, pg_buffercache in the reading database of the instance (postgres).
		got := wuScalar(t, nd, "wdb", `SELECT count(*)::text FROM pg_extension WHERE extname = 'pg_prewarm'`) + "+" + wuScalar(t, nd, "postgres", `SELECT count(*)::text FROM pg_extension WHERE extname = 'pg_buffercache'`)
		if got != "1+1" {
			t.Errorf("node %d has the extensions %q", nd.Index, got)
		}
	}

	// The buffers of the primaries are emptied (the evicting function is the test's own tool), then a manual run of the table.
	var holders []*clustertest.Node
	for _, nd := range c.Nodes {
		if wuScalar(t, nd, "wdb", `SELECT (to_regclass('public.big') IS NOT NULL AND NOT pg_is_in_recovery())::text`) == "true" {
			holders = append(holders, nd)
		}
	}
	if len(holders) == 0 {
		t.Fatal("no server holds the table as a primary")
	}
	for _, nd := range holders {
		// The test's own tool: the evicting function lives in the extension of the database that holds the table.
		if _, err := nd.ServicePG("wdb").Exec(ctx, "CREATE EXTENSION IF NOT EXISTS pg_buffercache"); err != nil {
			t.Fatal(err)
		}
		if _, err := nd.ServicePG("wdb").Exec(ctx, "CHECKPOINT"); err != nil {
			t.Fatal(err)
		}
		wuScalar(t, nd, "wdb", `SELECT count(*)::text FROM (SELECT pg_buffercache_evict_relation('big'::regclass)) s`)
		if left := wuCount(t, nd, "wdb", "big"); left > 20 {
			t.Fatalf("node %d: %d blocks left after the eviction", nd.Index, left)
		}
	}
	pages := wuScalar(t, holders[0], "wdb", `SELECT (pg_relation_size('big'::regclass) / current_setting('block_size')::int)::text`)
	run := n.Expect(202, "POST", "/warmup/runs", map[string]any{"tables": []any{map[string]any{"database": "wdb", "schema": "public", "table": "big"}}})
	done := n.WaitTask(clustertest.TaskID(run), 10*time.Minute)
	if done["state"] != "done" {
		t.Fatalf("the run ended %v: %v\n%s", done["state"], done["error"], n.LogTail(3000))
	}
	runs := n.Expect(200, "GET", "/warmup/runs", nil)
	items := anyList(runs["items"])
	if len(items) == 0 {
		t.Fatalf("no run is listed: %v", runs)
	}
	r := items[0].(map[string]any)
	if r["state"] != "succeeded" {
		t.Fatalf("the run is %v: %v", r["state"], r)
	}
	for _, nd := range holders {
		got := wuCount(t, nd, "wdb", "big")
		var want int
		_, _ = fmt.Sscan(pages, &want)
		if got < want*9/10 {
			t.Errorf("node %d: %d of %d blocks of the table are in the buffers after the run", nd.Index, got, want)
		}
		t.Logf("node %d: %d of %s blocks resident after the run", nd.Index, got, pages)
	}

	// A second run while none is active is allowed, and the keeper's surfaces stay closed.
	if st, pr := n.Do("GET", "/warmup/tables", nil, nil); st != 409 || pr["code"] != "warmup_disabled" {
		t.Errorf("the keeper part opened by itself: %d %v", st, pr)
	}
	// The switch off removes nothing.
	if st, pr := n.Do("PUT", "/warmup/databases/wdb", map[string]any{"enabled": false}, nil); st != 200 {
		t.Fatalf("switching the database off: %d %v", st, pr)
	}
	if got := wuScalar(t, n, "wdb", `SELECT count(*)::text FROM pg_extension WHERE extname = 'pg_prewarm'`); got != "1" {
		t.Errorf("the switch off removed an extension: %s left", got)
	}
}

// The keeper: a table with a policy that loses its buffers is read back by the keeper without anybody asking (the passes of the job warmup.keeper).
func TestWarmupKeeperReadsAnEvictedPolicyTableBack(t *testing.T) {
	c := clustertest.New(t, 1)
	n := c.Leader()
	n.Start()
	n.InitCluster("warm-keeper")
	ctx := context.Background()
	body := n.Expect(202, "POST", "/databases", map[string]any{"name": "wdb"})
	n.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	admin := n.MustPG(clustertest.AdminUser, clustertest.AdminPass, "wdb")
	for _, q := range []string{
		// Autovacuum is off for this table: its first autovacuum and autoanalyze (the naptime is one minute, so they fall at a random moment of
		// the test) read a sample of 260 blocks through the normal buffers, which is not the keeper and must not count as the keeper reading.
		"CREATE TABLE big (id int PRIMARY KEY, pad text) WITH (autovacuum_enabled = false)",
		"INSERT INTO big SELECT g, repeat('x', 200) FROM generate_series(1, 40000) g",
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	n.Expect(200, "PATCH", "/warmup/settings", map[string]any{
		"enabled": true,
		"keeper":  map[string]any{"enabled": true, "probeSeconds": 10, "intervalSeconds": 60, "afterStartDelaySeconds": 0},
	})
	n.WaitTaskDone(clustertest.TaskID(n.Expect(202, "PUT", "/warmup/databases/wdb", map[string]any{"enabled": true})), 6*time.Minute)
	// 503 service_unavailable with a retry hint is the documented answer when the primary of the map group cannot be read for a moment (seen once in
	// seven runs right after the install); the caller tries again, as the answer says.
	policyBody := map[string]any{
		"options": map[string]any{"enabled": true, "indexes": true, "toast": false, "newestPartitions": nil, "priority": 100, "targetPercent": 95, "standbys": nil},
	}
	for try := 0; ; try++ {
		st, pr := n.Do("PUT", "/databases/wdb/schemas/public/tables/big/warm-policy", policyBody, nil)
		if st == 200 {
			break
		}
		if st != 503 || try >= 12 {
			t.Fatalf("PUT warm-policy: %d %v", st, pr)
		}
		time.Sleep(5 * time.Second)
	}
	if tb := n.Expect(200, "GET", "/warmup/tables", nil); len(anyList(tb["items"])) != 1 {
		t.Fatalf("the list of warm tables: %v", tb)
	}
	svc := n.ServicePG("wdb")
	for _, q := range []string{"CREATE EXTENSION IF NOT EXISTS pg_buffercache", "CHECKPOINT"} {
		if _, err := svc.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	pages := wuScalar(t, n, "wdb", `SELECT (pg_relation_size('big'::regclass) / current_setting('block_size')::int)::text`)
	var want int
	_, _ = fmt.Sscan(pages, &want)
	if _, err := svc.Exec(ctx, "SELECT pg_buffercache_evict_relation('big'::regclass)"); err != nil {
		t.Fatal(err)
	}
	if left := wuCount(t, n, "wdb", "big"); left > want/10 {
		t.Fatalf("%d of %d blocks left after the eviction", left, want)
	}
	deadline := time.Now().Add(6 * time.Minute)
	for {
		got := wuCount(t, n, "wdb", "big")
		if got >= want*9/10 {
			t.Logf("the keeper brought back %d of %d blocks", got, want)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the keeper did not read the table back: %d of %d blocks\n%s", got, want, n.LogTail(3000))
		}
		time.Sleep(5 * time.Second)
	}
	// Switching the master off stops it: nothing reads the table back any more.
	n.Expect(200, "PATCH", "/warmup/settings", map[string]any{"enabled": false})
	if _, err := svc.Exec(ctx, "SELECT pg_buffercache_evict_relation('big'::regclass)"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(90 * time.Second)
	if got := wuCount(t, n, "wdb", "big"); got > want/10 {
		t.Errorf("the keeper read the table back with the master switch off: %d of %d blocks", got, want)
	}
}

// The memory profile: staged whole, taken back, staged again and taken up by a restart that an administrator starts.
func TestWarmupMemoryProfileIsStagedRevertedAndTakenUpByARestart(t *testing.T) {
	c := clustertest.New(t, 1)
	n := c.Leader()
	n.Start()
	n.InitCluster("warm-memory")
	// The profile choice needs its switch.
	cur := n.Expect(200, "GET", "/this-server/settings", nil)
	quota := cur["memoryQuota"].(map[string]any)["totalMegabytes"]
	if st, pr := n.Do("PATCH", "/this-server/settings", map[string]any{"memoryQuota": map[string]any{"totalMegabytes": quota, "profile": "analytic"}}, nil); st != 409 || pr["code"] != "warmup_disabled" {
		t.Fatalf("a profile with the switch off: %d %v", st, pr)
	}
	n.Expect(200, "PATCH", "/warmup/settings", map[string]any{"enabled": true, "profiles": map[string]any{"enabled": true}})
	before := wuScalar(t, n, "postgres", `SELECT current_setting('shared_buffers')`)
	beforeWork := wuScalar(t, n, "postgres", `SELECT current_setting('work_mem') || '/' || current_setting('maintenance_work_mem')`)

	staged := n.Expect(200, "PATCH", "/this-server/settings", map[string]any{"memoryQuota": map[string]any{"totalMegabytes": quota, "profile": "analytic"}})
	if staged["memoryStaged"] == nil || staged["restartRequired"] != true {
		t.Fatalf("the profile was not staged: %v", staged)
	}
	// The staged profile is analytic: it differs from balanced in work_mem and maintenance_work_mem (not in shared_buffers), so those are compared.
	if !strings.Contains(fmt.Sprint(staged["memoryStaged"]), "work_mem") {
		t.Fatalf("the staged analytic profile changes no work_mem setting: %v", staged["memoryStaged"])
	}
	if now := wuScalar(t, n, "postgres", `SELECT current_setting('work_mem') || '/' || current_setting('maintenance_work_mem')`); now != beforeWork {
		t.Fatalf("a staged change changed the running instance: %s -> %s", beforeWork, now)
	}
	// A second change while one waits is refused, and nothing is written.
	if st, pr := n.Do("PATCH", "/this-server/settings", map[string]any{"memoryQuota": map[string]any{"totalMegabytes": quota, "profile": "cache"}}, nil); st != 409 || pr["code"] != "memory_change_staged" {
		t.Fatalf("a second staged change: %d %v", st, pr)
	}
	// Taken back: the instance keeps what it runs.
	n.WaitTaskDone(clustertest.TaskID(n.Expect(202, "POST", "/warmup/memory/revert", map[string]any{})), 5*time.Minute)
	if after := n.Expect(200, "GET", "/this-server/settings", nil); after["memoryStaged"] != nil {
		t.Fatalf("the change is still staged after the revert: %v", after["memoryStaged"])
	}
	if st, pr := n.Do("POST", "/warmup/memory/revert", map[string]any{}, nil); st != 409 || pr["code"] != "nothing_staged" {
		t.Fatalf("a revert with nothing staged: %d %v", st, pr)
	}

	// Staged again, then the restart takes it up.
	n.Expect(200, "PATCH", "/this-server/settings", map[string]any{"memoryQuota": map[string]any{"totalMegabytes": quota, "profile": "cache"}})
	id := instanceIDOf(t, n)
	n.WaitTaskDone(clustertest.TaskID(n.Expect(202, "POST", "/this-server/instances/"+id+"/restart", map[string]any{})), 8*time.Minute)
	if after := n.Expect(200, "GET", "/this-server/settings", nil); after["memoryStaged"] != nil {
		t.Fatalf("still staged after the restart: %v", after["memoryStaged"])
	}
	if now := wuScalar(t, n, "postgres", `SELECT current_setting('shared_buffers')`); now == before {
		t.Errorf("the profile cache did not change shared_buffers (still %s)", now)
	}
}
