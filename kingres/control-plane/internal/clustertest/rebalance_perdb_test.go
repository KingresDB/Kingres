// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Issue 110 on a real cluster: two sharded databases (8 and 32 buckets) over four servers, a fifth server is added, and the rebalance
// balances each database on its own: the new server gets buckets of both, the preview and the report list the same moves, the totals add
// up, nothing is needed afterwards and no row is lost.
func TestRebalanceBalancesEachDatabaseOnItsOwn(t *testing.T) {
	const rows = 300
	c := clustertest.New(t, 5)
	for _, nd := range c.Nodes {
		nd.Extra = []string{"-rebalance-retry-backoff", "1s"}
		nd.Start()
	}
	tokens := make([]string, len(c.Nodes))
	for i, nd := range c.Nodes {
		tokens[i] = nd.SetupToken()
	}
	l := c.Leader()
	l.InitCluster("multi")
	dbs := map[string]int{"perdb_a": 8, "perdb_b": 32}
	for name, buckets := range dbs {
		body := l.Expect(202, "POST", "/databases", map[string]any{"name": name, "sharding": map[string]any{"enabled": true, "bucketCount": buckets}})
		l.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
		sc := l.ServicePG(name)
		if _, err := sc.Exec(context.Background(), `CREATE TABLE items (id bigint PRIMARY KEY, val text)`); err != nil {
			t.Fatal(err)
		}
		body = l.Expect(202, "PUT", "/databases/"+name+"/schemas/public/tables/items/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
		l.WaitTaskDone(clustertest.TaskID(body), 2*time.Minute)
		if _, err := sc.Exec(context.Background(), `INSERT INTO items SELECT g, 'row' FROM generate_series(1, $1::int) g`, rows); err != nil {
			t.Fatal(err)
		}
	}
	add := func(i int) {
		if i == 1 {
			if st, body := c.Nodes[1].JoinFrom(l, ""); st != http.StatusAccepted {
				t.Fatalf("join-cluster: %d %v\n%s", st, body, c.Dump())
			}
			c.Nodes[1].WaitSetup(8 * time.Minute)
		} else {
			st, body := l.AddServer(c.Nodes[i], tokens[i], "")
			if st != http.StatusAccepted {
				t.Fatalf("add server: %d %v\n%s", st, body, c.Dump())
			}
			l.WaitTaskDone(clustertest.TaskID(body), 8*time.Minute)
		}
		if !c.Nodes[i].Login(clustertest.AdminUser, clustertest.AdminPass) {
			t.Fatalf("no sign-in on node %d", i)
		}
	}
	for i := 1; i < 4; i++ {
		add(i)
	}
	per := func(db string) map[string]int {
		rs, err := l.ServicePG(db).Query(context.Background(), `SELECT n.host, count(*) FROM kingres.bucket_map m JOIN kingres.node n ON n.group_id = m.group_id AND n.role = 'primary' AND n.is_active GROUP BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		out := map[string]int{}
		for rs.Next() {
			var h string
			var n int
			if err := rs.Scan(&h, &n); err != nil {
				t.Fatal(err)
			}
			out[h] = n
		}
		return out
	}
	rep := waitReport(t, l, clustertest.TaskID(l.Expect(202, "POST", "/rebalance", nil)), 10*time.Minute)
	if rep["outcome"] != "completed" {
		t.Fatalf("the first rebalance: %v", rep)
	}
	t.Logf("before the fifth server: A %v B %v", per("perdb_a"), per("perdb_b"))
	add(4)
	plan := l.Expect(200, "POST", "/rebalance/plan", map[string]any{"moveLimit": 500})
	planned := movesKeys(anyList(plan["moves"]))
	t.Logf("plan: needed=%v moves=%d totals=%v", plan["needed"], len(planned), plan["totals"])
	rep = waitReport(t, l, clustertest.TaskID(l.Expect(202, "POST", "/rebalance", nil)), 10*time.Minute)
	totals, _ := rep["totals"].(map[string]any)
	t.Logf("report: outcome=%v totals=%v", rep["outcome"], totals)
	if rep["outcome"] != "completed" {
		t.Fatalf("outcome: %v", rep)
	}
	done, _ := totals["movesDone"].(float64)
	failed, _ := totals["movesFailed"].(float64)
	skipped, _ := totals["movesSkipped"].(float64)
	if totals["movesTotal"].(float64) != done+failed+skipped {
		t.Errorf("movesTotal %v != done %v + failed %v + skipped %v", totals["movesTotal"], done, failed, skipped)
	}
	made := movesKeys(anyList(rep["moves"]))
	if len(made) != len(planned) {
		t.Errorf("the plan lists %d moves, the report %d", len(planned), len(made))
	}
	for k := range planned {
		if !made[k] {
			t.Errorf("planned move %s is not in the report", k)
		}
	}
	a, b := per("perdb_a"), per("perdb_b")
	t.Logf("after: A %v B %v", a, b)
	newHost := c.Nodes[4].Host
	if a[newHost] < 1 || a[newHost] > 2 || b[newHost] < 6 || b[newHost] > 7 {
		t.Errorf("the new server holds %d of A and %d of B, want 1-2 and 6-7", a[newHost], b[newHost])
	}
	// the test cluster has no standbys, so replicasMissing is expected; any reason of balance is not
	if st := rbStatus(l); fmt.Sprint(st["reasons"]) != "[replicasMissing]" && fmt.Sprint(st["reasons"]) != "[]" {
		t.Errorf("status after: needed=%v reasons=%v", st["needed"], st["reasons"])
	}
	for name := range dbs {
		var n int
		var sum int64
		if err := l.ServicePG(name).QueryRow(context.Background(), `SELECT count(*), sum(id) FROM items`).Scan(&n, &sum); err != nil {
			t.Fatal(err)
		}
		if n != rows || sum != int64(rows)*(rows+1)/2 {
			t.Errorf("%s: %d rows, sum %d", name, n, sum)
		}
	}
}
