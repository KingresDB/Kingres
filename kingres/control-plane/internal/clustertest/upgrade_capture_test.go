// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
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

// dumpFailoverState is what a failover test prints when it fails: for every node that answers, every column of the failover runs, their groups and the failover and standby tasks
// (state, lease holder, lease expiry, step, detail), read from the system database of that node's own instance, and then the stacks of every kingresd (a quit signal makes
// the process write them into its log, which the cleanup of the rig prints). Each node is read in a goroutine of its own, so that a node that does not answer cannot hold the
// others.
func dumpFailoverState(t *testing.T, c *clustertest.Cluster) {
	t.Helper()
	var mu sync.Mutex
	var out strings.Builder
	var wg sync.WaitGroup
	for _, nd := range c.Nodes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var b strings.Builder
			defer func() {
				_ = recover()
				mu.Lock()
				out.WriteString(b.String())
				mu.Unlock()
			}()
			fmt.Fprintf(&b, "---- system database as read on %s\n", nd.Host)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			db := nd.ServicePG("kingres_system")
			defer db.Close(context.Background())
			for _, q := range []struct{ name, sql string }{
				{"failover_run", `SELECT to_jsonb(r)::text FROM kingres_cp.failover_run r ORDER BY task_id`},
				{"failover_group", `SELECT to_jsonb(g)::text FROM kingres_cp.failover_group g ORDER BY task_id, 1`},
				{"task failover*/standby*", `SELECT to_jsonb(k)::text FROM kingres_cp.task k WHERE kind LIKE 'failover%' OR kind LIKE 'standby%' OR kind LIKE 'switchover%' ORDER BY id`},
			} {
				rs, err := db.Query(ctx, q.sql)
				if err != nil {
					fmt.Fprintf(&b, "%s: %v\n", q.name, err)
					continue
				}
				for rs.Next() {
					var s string
					if rs.Scan(&s) == nil {
						fmt.Fprintf(&b, "%s: %s\n", q.name, s)
					}
				}
				rs.Close()
			}
		}()
	}
	wg.Wait()
	t.Logf("the failover state of every node:\n%s", out.String())
	for _, nd := range c.Nodes {
		nd.DumpGoroutines()
		t.Logf("the end of the log of %s after its stacks were written:\n%s", nd.Host, nd.LogTail(30000))
	}
}
