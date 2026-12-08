// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// The cluster tests of phase 23 (clone and snapshot of a database and of a table; design section 26, T3 to T32). They are written on three servers with a
// standby for every group, on the sharded database "fo" of the failover tests, and they are NOT RUN yet: they compile (go vet, GOOS=linux) and wait for the
// coordinator's heavy run on PostgreSQL 18 and 19 (see the worklog of branch p23-impl). The first run decides the timing constants.

const (
	csDB   = "fo"
	csRows = 200 // accounts of the invariant table
	csBal  = 100 // the balance of each at the start: the total never changes
)

// csRounds is how many clones or snapshots the cut tests take (the design says a hundred; the default is smaller so that a first run ends).
func csRounds() int {
	if v, err := strconv.Atoi(os.Getenv("KINGRES_CS_ROUNDS")); err == nil && v > 0 {
		return v
	}
	return 5
}

// csReady makes the cluster of the tests: three servers with standbys, the three parts of the phase on, and the distributed table acc (csRows rows of csBal).
func csReady(t *testing.T, lease ...string) (*clustertest.Cluster, *clustertest.Node) {
	t.Helper()
	c, _, _ := foClusterWith(t, lease...)
	leader := c.Leader()
	leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	leader.Expect(200, "PUT", "/settings/clone-snapshot", map[string]any{
		"clone": map[string]any{"enabled": true}, "databaseSnapshots": map[string]any{"enabled": true}, "tableSnapshots": map[string]any{"enabled": true, "maxPerTable": 10}})
	csQuery(t, leader, csDB, "CREATE TABLE public.acc (id bigint PRIMARY KEY, bal bigint NOT NULL)")
	csTask(t, leader, "PUT", "/databases/"+csDB+"/schemas/public/tables/acc/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
	csQuery(t, leader, csDB, fmt.Sprintf("INSERT INTO public.acc SELECT g, %d FROM generate_series(1, %d) g", csBal, csRows))
	return c, leader
}

// csQuery runs one statement through the REST query operation and returns the rows.
func csQuery(t *testing.T, n *clustertest.Node, db, sql string) [][]any {
	t.Helper()
	out := expect200Retry(t, n, "POST", "/query", map[string]any{"database": db, "sql": sql}) // a server that was just restarted answers 503 for a while until its PostgreSQL instance is back
	raw, _ := out["rows"].([]any)
	rows := make([][]any, len(raw))
	for i, r := range raw {
		rows[i], _ = r.([]any)
	}
	return rows
}

// csTask sends a request that answers 202 and waits for its task to be done.
func csTask(t *testing.T, n *clustertest.Node, method, path string, body any) map[string]any {
	t.Helper()
	out := n.Expect(202, method, path, body)
	res := n.WaitTaskDone(clustertest.TaskID(out), 15*time.Minute)
	return res
}

// csTaskEnds is csTask for a task that may fail: it returns the finished task whatever its state.
func csTaskEnds(t *testing.T, n *clustertest.Node, method, path string, body any, d time.Duration) map[string]any {
	t.Helper()
	out := n.Expect(202, method, path, body)
	return n.WaitTask(clustertest.TaskID(out), d)
}

// csSum returns the number of accounts and their total in a database, read through the router.
func csSum(t *testing.T, n *clustertest.Node, db string) (count, sum int64) {
	t.Helper()
	rows := csQuery(t, n, db, "SELECT count(*), coalesce(sum(bal), 0) FROM public.acc")
	if len(rows) != 1 || len(rows[0]) != 2 {
		t.Fatalf("the totals of %s: %v", db, rows)
	}
	return csInt(t, rows[0][0]), csInt(t, rows[0][1])
}

// csInt reads a number of a query answer (a JSON number, or a string for a large one).
func csInt(t *testing.T, v any) int64 {
	t.Helper()
	switch x := v.(type) {
	case float64:
		return int64(x)
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		if err != nil {
			t.Fatalf("not a number: %q", x)
		}
		return n
	}
	t.Fatalf("not a number: %v (%T)", v, v)
	return 0
}

// csInvariant fails unless the database holds every account and the total of the start.
func csInvariant(t *testing.T, n *clustertest.Node, db string) {
	t.Helper()
	count, sum := csSum(t, n, db)
	if count != csRows || sum != csRows*csBal {
		t.Fatalf("database %s: %d accounts with the total %d, want %d with %d (a transaction is half in the copy)", db, count, sum, csRows, csRows*csBal)
	}
}

// csSnapshots lists the snapshots of a database, the newest first.
func csSnapshots(t *testing.T, n *clustertest.Node, db string) []map[string]any {
	t.Helper()
	return items(t, n.Expect(200, "GET", "/databases/"+db+"/snapshots", nil))
}

// csSnapshotID reads the id of a snapshot of the list.
func csSnapshotID(s map[string]any) int64 { id, _ := s["id"].(float64); return int64(id) }

// csTakeSnapshot takes a snapshot of the database and returns its id.
func csTakeSnapshot(t *testing.T, n *clustertest.Node, db, label string) int64 {
	t.Helper()
	csTask(t, n, "POST", "/databases/"+db+"/snapshots", map[string]any{"label": label, "acknowledgeClosure": true, "expectedClosedSecondsMax": 900})
	for _, s := range csSnapshots(t, n, db) {
		if s["label"] == label && s["state"] == "ready" {
			return csSnapshotID(s)
		}
	}
	t.Fatalf("the snapshot %q is not ready in the list", label)
	return 0
}

// csCloneBody is the request of a clone with data.
func csCloneBody(name string) map[string]any {
	return map[string]any{"name": name, "mode": "data", "acknowledgeClosure": true, "expectedClosedSecondsMax": 900}
}

// csOpen fails unless the database accepts a session of the service role on every server that runs a primary of it.
func csOpen(t *testing.T, c *clustertest.Cluster, db string) {
	t.Helper()
	csQuery(t, c.Leader(), db, "SELECT 1")
}

// csPrivateDatabases lists the databases with a private prefix on every running server's own instance (the instance of the server's first group).
func csPrivateDatabases(t *testing.T, c *clustertest.Cluster) map[int][]string {
	t.Helper()
	ctx := context.Background()
	out := map[int][]string{}
	for _, n := range c.Nodes {
		if !n.Running() {
			continue
		}
		conn := n.ServicePG("postgres")
		rows, err := conn.Query(ctx, `SELECT datname FROM pg_database WHERE datname ~ '^kingres_(clone|snap|import|transfer)_' ORDER BY 1`)
		if err != nil {
			_ = conn.Close(ctx)
			t.Fatal(err)
		}
		for rows.Next() {
			var d string
			_ = rows.Scan(&d)
			out[n.Index] = append(out[n.Index], d)
		}
		rows.Close()
		_ = conn.Close(ctx)
	}
	return out
}

// csLoad runs transfers between two accounts in one multi-node transaction until it is stopped. The total of the accounts never changes, so a copy that holds a
// half transaction shows a different total. Errors are counted, not fatal: a closure and a failover make some of them.
type csLoad struct {
	stop chan struct{}
	once sync.Once
	wg   sync.WaitGroup
	mu   sync.Mutex
	ok   int
	errs int
}

func startCsLoad(t *testing.T, c *clustertest.Cluster, workers int) *csLoad {
	l := &csLoad{stop: make(chan struct{})}
	for i := 0; i < workers; i++ {
		n := c.Nodes[i%len(c.Nodes)]
		l.wg.Add(1)
		go func(seed int) {
			defer l.wg.Done()
			ctx := context.Background()
			conn := n.ServicePG(csDB)
			defer func() { _ = conn.Close(ctx) }()
			for k := seed; ; k++ {
				select {
				case <-l.stop:
					return
				default:
				}
				a, b := k%csRows+1, (k*7+3)%csRows+1
				if a == b {
					continue
				}
				tx, err := conn.Begin(ctx)
				if err == nil {
					_, err = tx.Exec(ctx, `UPDATE public.acc SET bal = bal - 1 WHERE id = $1`, a)
				}
				if err == nil {
					_, err = tx.Exec(ctx, `UPDATE public.acc SET bal = bal + 1 WHERE id = $1`, b)
				}
				if err == nil {
					err = tx.Commit(ctx)
				} else if tx != nil {
					_ = tx.Rollback(ctx)
				}
				l.mu.Lock()
				if err != nil {
					l.errs++
				} else {
					l.ok++
				}
				l.mu.Unlock()
				if err != nil {
					time.Sleep(200 * time.Millisecond)
				}
			}
		}(i * 1000)
	}
	return l
}

// Stop ends the load and returns the transfers that committed and those that failed.
func (l *csLoad) Stop() (ok, errs int) {
	l.once.Do(func() { close(l.stop) })
	l.wg.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ok, l.errs
}

// csClosures counts the closure records of the system database, read as the service role of the leader's server.
func csClosures(t *testing.T, n *clustertest.Node) int {
	t.Helper()
	ctx := context.Background()
	conn := n.ServicePG("kingres_system")
	defer func() { _ = conn.Close(ctx) }()
	var k int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.db_closure`).Scan(&k); err != nil {
		t.Fatal(err)
	}
	return k
}

// csService runs one statement as the service role of the node, in the database of the instance the node serves.
func csService(t *testing.T, n *clustertest.Node, db, sql string) {
	t.Helper()
	ctx := context.Background()
	c := n.ServicePG(db)
	defer func() { _ = c.Close(ctx) }()
	if _, err := c.Exec(ctx, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// csServiceCountSum runs a statement that gives a count and a sum, as the service role of the node.
func csServiceCountSum(t *testing.T, n *clustertest.Node, db, sql string) (count, sum int64) {
	t.Helper()
	ctx := context.Background()
	c := n.ServicePG(db)
	defer func() { _ = c.Close(ctx) }()
	if err := c.QueryRow(ctx, sql).Scan(&count, &sum); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return count, sum
}

// csSnapshotCountSum reads the copy of a table snapshot (the table is named t<id>_<nonce> in the schema kingres_snapshot, the nonce is not known to a test) as the service role.
func csSnapshotCountSum(t *testing.T, n *clustertest.Node, db string, id int64) (count, sum int64) {
	t.Helper()
	ctx := context.Background()
	c := n.ServicePG(db)
	defer func() { _ = c.Close(ctx) }()
	var name string
	if err := c.QueryRow(ctx, `SELECT c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace s ON s.oid = c.relnamespace WHERE s.nspname = 'kingres_snapshot' AND c.relkind IN ('r', 'p') AND c.relname LIKE $1`,
		fmt.Sprintf(`t%d\_%%`, id)).Scan(&name); err != nil {
		t.Fatalf("the table of snapshot %d is not in the schema kingres_snapshot: %v", id, err)
	}
	if err := c.QueryRow(ctx, `SELECT count(*), coalesce(sum(bal), 0) FROM kingres_snapshot.`+pgxIdent(name)).Scan(&count, &sum); err != nil {
		t.Fatalf("reading the copy of snapshot %d: %v", id, err)
	}
	return count, sum
}

func pgxIdent(s string) string { return pgx.Identifier{s}.Sanitize() }
