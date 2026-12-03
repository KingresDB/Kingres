// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/jackc/pgx/v5"
)

// standbyRow is a row of kingres_cp.standby, and standbyTask a task of a kind standby.*, as the capture of a run that does not end shows them.
type standbyRow struct {
	ID, Group, Generation int64
	Server, Primary       string
	State                 string
	NeedsRebuild          bool
	Diverged              bool
	Updated               string
}

type standbyTask struct {
	ID                                 int64
	Kind, State, Step, Detail, Subject string
}

// formatStandbyCapture writes the rows and the tasks as lines, the groups in order, so that a log of a failed run says what each standby was doing.
func formatStandbyCapture(rows []standbyRow, tasks []standbyTask) string {
	var b strings.Builder
	fmt.Fprintf(&b, "standby rows (%d):\n", len(rows))
	for _, r := range rows {
		fmt.Fprintf(&b, "  group %d standby %d on %s (primary %s): state %s, needs_rebuild %v, diverged %v, generation %d, updated %s\n", r.Group, r.ID, r.Server, r.Primary, r.State, r.NeedsRebuild, r.Diverged, r.Generation, r.Updated)
	}
	fmt.Fprintf(&b, "standby tasks (%d):\n", len(tasks))
	for _, t := range tasks {
		fmt.Fprintf(&b, "  task %d %s on %s: %s, step %q, detail %q\n", t.ID, t.Kind, t.Subject, t.State, t.Step, t.Detail)
	}
	return b.String()
}

// captureStandbys reads the rows and the tasks from the system database of the leader.
func captureStandbys(c *clustertest.Cluster) (out string) {
	defer func() {
		if r := recover(); r != nil {
			out = fmt.Sprintf("the standby rows could not be read: %v", r)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db := c.Leader().ServicePG("kingres_system")
	var rows []standbyRow
	rs, err := db.Query(ctx, `SELECT standby_id, group_id, generation, server_id, coalesce(primary_server, ''), state, needs_rebuild, coalesce(diverged, false), updated_at::text FROM kingres_cp.standby ORDER BY group_id, standby_id`)
	if err != nil {
		return "the standby rows could not be read: " + err.Error()
	}
	for rs.Next() {
		var r standbyRow
		if err := rs.Scan(&r.ID, &r.Group, &r.Generation, &r.Server, &r.Primary, &r.State, &r.NeedsRebuild, &r.Diverged, &r.Updated); err != nil {
			rs.Close()
			return "the standby rows could not be read: " + err.Error()
		}
		rows = append(rows, r)
	}
	rs.Close()
	var tasks []standbyTask
	ts, err := db.Query(ctx, `SELECT id, kind, state, subject_id, coalesce(progress->>'currentStep', ''), coalesce(to_jsonb(t)->>'detail', '') FROM kingres_cp.task t WHERE kind LIKE 'standby.%' ORDER BY id DESC LIMIT 20`)
	if err != nil {
		return formatStandbyCapture(rows, nil) + "the standby tasks could not be read: " + err.Error()
	}
	for ts.Next() {
		var k standbyTask
		if err := ts.Scan(&k.ID, &k.Kind, &k.State, &k.Subject, &k.Step, &k.Detail); err != nil {
			ts.Close()
			return formatStandbyCapture(rows, tasks) + "the standby tasks could not be read: " + err.Error()
		}
		tasks = append(tasks, k)
	}
	ts.Close()
	return formatStandbyCapture(rows, tasks)
}

func TestTheStandbyCaptureSaysWhatEachStandbyWasDoing(t *testing.T) {
	got := formatStandbyCapture(
		[]standbyRow{{ID: 4, Group: 0, Generation: 2, Server: "127.0.0.3", Primary: "127.0.0.2", State: "creating", NeedsRebuild: true, Updated: "2026-12-01 07:00:00+00"}},
		[]standbyTask{{ID: 9, Kind: "standby.create", State: "running", Step: "Copy", Detail: "Copying the primary of shard group 0", Subject: "0:127.0.0.3"}})
	for _, want := range []string{"standby rows (1)", "group 0 standby 4 on 127.0.0.3 (primary 127.0.0.2): state creating, needs_rebuild true, diverged false, generation 2", "standby tasks (1)", `task 9 standby.create on 0:127.0.0.3: running, step "Copy"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if empty := formatStandbyCapture(nil, nil); !strings.Contains(empty, "standby rows (0)") || !strings.Contains(empty, "standby tasks (0)") {
		t.Errorf("an empty capture: %q", empty)
	}
}

// dumpFailoverState is what a failover test prints when it fails: every column of the failover runs, their groups and the failover, standby and switchover tasks (state, lease
// holder, lease expiry, step, detail), read from the system database where it lives now (the port of the primary of group 0 in the topology that a live node reports, with the
// service password of each node in turn: the instance of the first leader is down after a failover), and then the stacks of every kingresd (a quit signal makes the process
// write them into its log, which is printed). A connection that fails is printed with its error and the next one is tried.
func dumpFailoverState(t *testing.T, c *clustertest.Cluster) {
	t.Helper()
	var out strings.Builder
	ports := map[int]string{}
	for _, nd := range c.Nodes {
		code, topo := nd.Do("GET", "/replication/topology", nil, nil)
		fmt.Fprintf(&out, "topology on %s: %d\n", nd.Host, code)
		groups, _ := topo["groups"].([]any)
		for _, g := range groups {
			gm, _ := g.(map[string]any)
			if id, _ := gm["id"].(float64); id != 0 {
				continue
			}
			pm, _ := gm["primary"].(map[string]any)
			if p, ok := pm["port"].(float64); ok {
				ports[int(p)] = fmt.Sprint(pm["serverId"], " ", pm["state"])
			}
			fmt.Fprintf(&out, "  group 0 on %s: health %v, lease %v, primary %v, standbys %v\n", nd.Host, gm["health"], gm["lease"], gm["primary"], gm["standbys"])
		}
	}
	for _, nd := range c.Nodes {
		if len(ports) > 0 {
			break
		}
		ports[nd.PGPort] += " (first port of " + nd.Host + ")"
	}
	done := false
	for port, what := range ports {
		for _, nd := range c.Nodes {
			if done {
				break
			}
			pw, err := os.ReadFile(filepath.Join(nd.DataDir, "service-credentials"))
			if err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			db, err := nd.PGAt(ctx, port, "kingresd", strings.TrimSpace(string(pw)), "kingres_system")
			if err != nil {
				fmt.Fprintf(&out, "port %d (%s) with the credentials of %s: %v\n", port, what, nd.Host, err)
				cancel()
				continue
			}
			var has bool
			if err := db.QueryRow(ctx, "SELECT to_regclass('kingres_cp.failover_run') IS NOT NULL").Scan(&has); err != nil || !has {
				fmt.Fprintf(&out, "port %d (%s) is not the system database (%v)\n", port, what, err)
				_ = db.Close(context.Background())
				cancel()
				continue
			}
			fmt.Fprintf(&out, "---- system database on port %d (%s), credentials of %s\n", port, what, nd.Host)
			for _, q := range []struct{ name, sql string }{
				{"failover_run", `SELECT to_jsonb(r)::text FROM kingres_cp.failover_run r ORDER BY task_id`},
				{"failover_group", `SELECT to_jsonb(g)::text FROM kingres_cp.failover_group g ORDER BY task_id`},
				{"failover_event", "SELECT to_jsonb(e)::text FROM kingres_cp.failover_event e ORDER BY task_id"},
				{"standby rows", "SELECT to_jsonb(s)::text FROM kingres_cp.standby s ORDER BY group_id, standby_id"},
				{"task failover/standby/switchover", `SELECT to_jsonb(k)::text FROM kingres_cp.task k WHERE kind LIKE '%failover%' OR kind LIKE 'standby%' OR kind LIKE 'switchover%' OR kind = 'cluster.upgrade' OR id IN (SELECT task_id FROM kingres_cp.failover_run) ORDER BY id`},
			} {
				rs, err := db.Query(ctx, q.sql)
				if err != nil {
					fmt.Fprintf(&out, "%s: %v\n", q.name, err)
					continue
				}
				for rs.Next() {
					var s string
					if rs.Scan(&s) == nil {
						fmt.Fprintf(&out, "%s: %s\n", q.name, s)
					}
				}
				rs.Close()
			}
			_ = db.Close(context.Background())
			cancel()
			done = true
		}
	}
	// what every instance that a live node lists is doing: the sessions of every database and the lock waits (a call that waits on a peer shows here as a session that is not idle)
	all := map[int]string{}
	for _, nd := range c.Nodes {
		_, topo := nd.Do("GET", "/replication/topology", nil, nil)
		groups, _ := topo["groups"].([]any)
		for _, g := range groups {
			gm, _ := g.(map[string]any)
			list := []any{gm["primary"]}
			if sb, ok := gm["standbys"].([]any); ok {
				list = append(list, sb...)
			}
			for _, e := range list {
				em, _ := e.(map[string]any)
				if p, ok := em["port"].(float64); ok {
					all[int(p)] = fmt.Sprint("group ", gm["id"], " ", em["role"], " on ", em["serverId"], " ", em["state"])
				}
			}
		}
	}
	for port, what := range all {
		var db *pgx.Conn
		for _, nd := range c.Nodes {
			pw, err := os.ReadFile(filepath.Join(nd.DataDir, "service-credentials"))
			if err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			d, err := nd.PGAt(ctx, port, "kingresd", strings.TrimSpace(string(pw)), "postgres")
			cancel()
			if err == nil {
				db = d
				break
			}
		}
		if db == nil {
			fmt.Fprintf(&out, "---- activity of port %d (%s): no connection\n", port, what)
			continue
		}
		fmt.Fprintf(&out, "---- activity of port %d (%s)\n", port, what)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		for _, q := range []struct{ name, sql string }{
			{"sessions", `SELECT to_jsonb(a)::text FROM (SELECT pid, datname, usename, application_name, backend_type, state, wait_event_type, wait_event, query_start, xact_start, left(query, 200) AS query FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND backend_type IN ('client backend', 'walsender', 'background worker') ORDER BY query_start) a`},
			{"lock waits", `SELECT to_jsonb(l)::text FROM pg_locks l WHERE NOT granted`},
		} {
			rs, err := db.Query(ctx, q.sql)
			if err != nil {
				fmt.Fprintf(&out, "%s: %v\n", q.name, err)
				continue
			}
			for rs.Next() {
				var s string
				if rs.Scan(&s) == nil {
					fmt.Fprintf(&out, "%s: %s\n", q.name, s)
				}
			}
			rs.Close()
		}
		cancel()
		_ = db.Close(context.Background())
	}
	t.Logf("the failover state:\n%s", out.String())
	for _, nd := range c.Nodes {
		// the lines of the log that tell what the servers did (before the stacks fill the end of the file): every line that is not a request and not the repeating repair line
		var keep []string
		for _, l := range strings.Split(nd.Log(), "\n") {
			if l == "" || strings.Contains(l, `"msg":"request"`) || strings.Contains(l, "the repair of switchovers cannot read the cluster") || strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t") || !strings.HasPrefix(l, "{") {
				continue
			}
			keep = append(keep, l)
		}
		if len(keep) > 400 {
			keep = keep[len(keep)-400:]
		}
		t.Logf("the log lines of %s (not requests), last %d:\n%s", nd.Host, len(keep), strings.Join(keep, "\n"))
		nd.DumpGoroutines()
		// the stacks of the goroutines of the task engine and of the failover and standby code, whole, from the file that the stacks were written to
		var stacks, cur []string
		for _, l := range strings.Split(nd.Log(), "\n") {
			if strings.HasPrefix(l, "goroutine ") {
				if len(cur) > 0 && strings.Contains(strings.Join(cur, "\n"), "control-plane/internal/") {
					stacks = append(stacks, strings.Join(cur, "\n"))
				}
				cur = nil
			}
			cur = append(cur, l)
		}
		var b strings.Builder
		for _, s := range stacks {
			for _, key := range []string{"internal/task.", "internal/failover.", "internal/standby.", "internal/lease.", "cmd/kingresd", "main."} {
				if strings.Contains(s, key) {
					b.WriteString(s + "\n\n")
					break
				}
			}
		}
		t.Logf("the stacks of the control plane of %s:\n%s", nd.Host, b.String())
	}
}
