// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
)

// The standby/preload race (known issue of 0.2.0, fixed in two parts): a standby that is copied while the preload list changes used to come up without the new
// library, and nothing restarted it. These tests need the files of a release build (KINGRES_TEST_REAL_EXTENSIONS=1): the library is pgaudit.

// settledTask waits until the task is done, failed or paused (WaitTask returns for the first two only).
func settledTask(t *testing.T, n *clustertest.Node, id any, d time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		st, body := n.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
		if st == 200 {
			switch body["state"] {
			case "done", "failed", "paused":
				return body
			}
		}
		if time.Now().After(deadline) {
			sc := n.ServicePG("kingres_system")
			if rows, err := sc.Query(context.Background(), `SELECT standby_id, group_id, server_id, instance_id, coalesce(port, 0), state FROM kingres_cp.standby ORDER BY standby_id`); err == nil {
				for rows.Next() {
					var a, b, d, e int
					var s1, s2 string
					_ = rows.Scan(&a, &b, &s1, &d, &e, &s2)
					t.Logf("standby record %d: group %d server %s instance %d port %d state %s", a, b, s1, d, e, s2)
				}
				rows.Close()
			}
			if rows, err := sc.Query(context.Background(), `SELECT id, kind, state, lease_holder, lease_epoch, (lease_expires_at - clock_timestamp())::text FROM kingres_cp.task WHERE state IN ('running', 'pending', 'paused') OR id > (SELECT max(id) - 5 FROM kingres_cp.task) ORDER BY id`); err == nil {
				for rows.Next() {
					var a, ep int64
					var k, s string
					var h, ex *string
					_ = rows.Scan(&a, &k, &s, &h, &ep, &ex)
					t.Logf("task %d %s %s holder %v epoch %d lease in %v", a, k, s, h, ep, ex)
				}
				rows.Close()
			}
			var keep []string
			for _, l := range strings.Split(n.Log(), "\n") {
				if strings.Contains(l, `"msg":"request"`) || strings.Contains(l, "internal exec") {
					continue
				}
				if strings.Contains(l, "standby") || strings.Contains(l, "task") || strings.Contains(l, "lease") || strings.Contains(l, "scheduler") || strings.Contains(l, "ERROR") {
					keep = append(keep, l)
				}
			}
			if len(keep) > 70 {
				keep = keep[len(keep)-70:]
			}
			t.Logf("log of the leader (standby, task, lease lines):\n%s", strings.Join(keep, "\n"))
			t.Logf("goroutines of the leader that are in the task engine or the standby code:\n%s", engineStacks(n))
			t.Fatalf("task %v did not settle within %s: %v", id, d, body)
		}
		time.Sleep(2 * time.Second)
	}
}

// preloadBehind lists the instances that the state page shows as not as the list is, and the servers that differ.
func preloadBehind(t *testing.T, leader *clustertest.Node) (behind []string, instances int) {
	t.Helper()
	body := leader.Expect(200, "GET", "/cluster/preload", nil)
	for _, s := range anyList(body["servers"]) {
		sm := s.(map[string]any)
		for _, x := range anyList(sm["instances"]) {
			im := x.(map[string]any)
			instances++
			run := strs(im["running"])
			if im["state"] != "running" || im["pendingRestart"] == true || !strings.Contains(run, "pgaudit") {
				behind = append(behind, fmt.Sprintf("%v instance %v (%v group %v): %v running=[%s] configured=[%s]", sm["serverId"], im["instanceId"], im["role"], im["shardGroupId"], im["state"], run, strs(im["configured"])))
			}
		}
		if sm["differs"] == true {
			behind = append(behind, fmt.Sprintf("%v differs", sm["serverId"]))
		}
	}
	return behind, instances
}

// everyStandbyLoadsPgaudit connects to every standby of every group and reads shared_preload_libraries; it returns how many lack the library.
func everyStandbyLoadsPgaudit(t *testing.T, c *clustertest.Cluster, lg func(string, ...any)) (missing int) {
	t.Helper()
	tp := topology(t, c.Leader())
	for g, v := range tp {
		for _, sb := range v {
			n := nodeOf(c, sb.server)
			conn, err := tryStandbyConn(n, g, sb.port, "postgres")
			if err != nil {
				lg("standby of group %d on %s: %v", g, sb.server, err)
				missing++
				continue
			}
			var run string
			_ = conn.QueryRow(context.Background(), `SHOW shared_preload_libraries`).Scan(&run)
			_ = conn.Close(context.Background())
			lg("standby of group %d on %s runs %q", g, sb.server, run)
			if !strings.Contains(run, "pgaudit") {
				missing++
			}
		}
	}
	return missing
}

// REGRESSION: the preload list is changed right after the cluster is formed, while the first standbys are being created. A request that meets a standby that is
// being copied is refused with 409 operation_in_progress (the change must wait for the copy); when the standbys stream, the same request is accepted, the task
// ends done, the state page lists every instance and none is behind, and every standby runs the library.
func TestPreloadChangeWhileStandbysAreBeingCopied(t *testing.T) {
	if os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("REAL-EXTENSION TESTS SKIPPED: the installation of this run has no files of the bundled extensions of a release build (KINGRES_TEST_REAL_EXTENSIONS=1 is not set); the release gate runs this test with it")
	}
	start := time.Now()
	lg := func(f string, a ...any) { t.Logf("[+%5.1fs] "+f, append([]any{time.Since(start).Seconds()}, a...)...) }
	c := clustertest.Form(t, 3)
	leader := c.Leader()
	sc := leader.ServicePG("kingres_system")
	copying := func() int {
		var n int
		if err := sc.QueryRow(context.Background(), `SELECT count(*)::int FROM kingres_cp.standby WHERE state IN ('creating', 'rebuilding')`).Scan(&n); err != nil {
			return 0
		}
		return n
	}
	request := map[string]any{"libraries": []string{"pgaudit"}, "restart": true, "acknowledgeDowntime": true}
	refused := false
	var body map[string]any
	for time.Since(start) < 90*time.Second {
		if copying() == 0 {
			time.Sleep(500 * time.Millisecond)
			continue
		}
		st, b := leader.Do("PUT", "/cluster/preload", request, nil)
		lg("PUT /cluster/preload while a standby is being copied: %d %v", st, b["code"])
		if st == 409 {
			if b["code"] != "operation_in_progress" {
				t.Fatalf("the refusal has the code %v: %v", b["code"], b)
			}
			if d := fmt.Sprint(b["detail"]); !strings.Contains(d, "standby is being copied") {
				t.Errorf("the refusal does not say why: %v", d)
			}
			refused = true
		} else if st == 202 { // the copy ended between the two reads: the request was accepted
			body = b
		} else {
			t.Fatalf("PUT /cluster/preload: %d %v", st, b)
		}
		break
	}
	if !refused && body == nil {
		lg("no standby was seen being copied: the refusal is not exercised in this run")
	}
	waitStandbys(t, c, 1)
	if body == nil {
		until(t, 2*time.Minute, "the change of the list to be accepted once every standby streams", func() bool {
			st, b := leader.Do("PUT", "/cluster/preload", request, nil)
			if st == 202 {
				body = b
				return true
			}
			if st != 409 {
				t.Fatalf("PUT /cluster/preload: %d %v", st, b)
			}
			return false
		})
	}
	task := settledTask(t, leader, clustertest.TaskID(body), 10*time.Minute)
	lg("preload task: %v %v %v", task["state"], task["error"], task["detail"])
	if task["state"] != "done" {
		t.Fatalf("the preload change ended %v: %v", task["state"], task["error"])
	}
	if behind, n := preloadBehind(t, leader); len(behind) > 0 || n == 0 {
		t.Fatalf("after the task, %d instances are listed and these are behind: %v", n, behind)
	}
	if missing := everyStandbyLoadsPgaudit(t, c, lg); missing > 0 {
		t.Fatalf("%d standby instance(s) run without the library that the preload task reported as loaded", missing)
	}
}

// The long form of the proof: KINGRES_TEST_BALLAST_CHUNKS=8 KINGRES_TEST_WRITE_DELAY=15 and KINGRES_LEASE_DURATION=30s (the ballast of 800 MB stalls the lease rounds of a loaded
// machine for seven seconds, and with the lease of 10 s the primary is fenced under the insert, which has nothing to do with the standby).
// REGRESSION: a second standby for every group is copied from servers that hold data while the list changes (the copy begins AFTER the request was accepted, so
// the guard of the request cannot see it): the write of the list meets directories that are being copied (the write used to fail there, and the task ended
// retryable:false), and the standby that comes up with the list of the moment its configuration was rendered is found by the read back and restarted.
// The task ends done, or is paused naming a copy that outlasts the wait; after the copy (a paused task is resumed) every instance of
// every server runs the new list, and no step ended retryable:false.
func TestPreloadChangeDuringTheCopyOfAStandby(t *testing.T) {
	if os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("REAL-EXTENSION TESTS SKIPPED: the installation of this run has no files of the bundled extensions of a release build (KINGRES_TEST_REAL_EXTENSIONS=1 is not set); the release gate runs this test with it")
	}
	start := time.Now()
	lg := func(f string, a ...any) { t.Logf("[+%5.1fs] "+f, append([]any{time.Since(start).Seconds()}, a...)...) }
	c := clustertest.Form(t, 3)
	waitStandbys(t, c, 1)
	leader := c.Leader()
	chunks := 4     // 100 MB each, on every server (more makes the copies outlast the restarts of the primaries, which stalls a copy by itself: see the known issue in the report)
	writeDelay := 5 // seconds that the write of the list waits on every server (KINGRES_TEST_WRITE_DELAY; the long form of the proof uses 15 with 8 chunks)
	if v, err := strconv.Atoi(os.Getenv("KINGRES_TEST_WRITE_DELAY")); err == nil && v > 0 {
		writeDelay = v
	}
	if v, err := strconv.Atoi(os.Getenv("KINGRES_TEST_BALLAST_CHUNKS")); err == nil && v > 0 {
		chunks = v
	}
	for _, n := range c.Nodes {
		psExec(t, n, "postgres", `CREATE TABLE ballast (i int, pad text)`)
		for k := 0; k < chunks*4; k++ { // 25 MB at a time with a pause: a burst of 100 MB makes the lease rounds of a loaded machine miss their time and fences the primary
			ballastExec(t, n, `INSERT INTO ballast SELECT g, repeat('x', 1000) FROM generate_series(1, 25000) g`)
			time.Sleep(time.Second)
		}
	}
	lg("ballast made: %d MB on every server", chunks*100)
	dirs := func() map[string]bool {
		out := map[string]bool{}
		for _, n := range c.Nodes {
			m, _ := filepath.Glob(filepath.Join(n.DataDir, "instances", "*", "pgdata"))
			for _, d := range m {
				out[d] = true
			}
		}
		return out
	}
	before := dirs()
	// The write of the list on a server waits 5 s: the write steps then fall into the copy, or just after it.
	for _, n := range c.Nodes {
		n.SetFaults(fault.Spec{PreloadWriteDelaySeconds: writeDelay})
	}
	request := map[string]any{"libraries": []string{"pgaudit"}, "restart": true, "acknowledgeDowntime": true}
	st, body := leader.Do("PUT", "/cluster/preload", request, nil)
	if st != 202 {
		t.Fatalf("PUT /cluster/preload: %d %v", st, body)
	}
	id := clustertest.TaskID(body)
	if st, task, _ := leader.DoH("PATCH", "/settings/cluster", map[string]any{"defaultReplicaCount": 2}, map[string]string{"Prefer": "respond-async"}); st != 202 {
		t.Fatalf("raising the replica count: %d %v", st, task)
	}
	lg("the request was accepted (task %v) and a second standby for every group was asked for", id)
	// While the task runs, note whether a directory without its managed configuration exists (a copy in progress).
	overlap := 0
	var task map[string]any
	for {
		st, b := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
		if st == 200 {
			task = b
			if b["state"] == "done" || b["state"] == "failed" || b["state"] == "paused" {
				break
			}
			for d := range dirs() {
				if !before[d] {
					if _, err := os.Stat(filepath.Join(d, "kingres-managed.conf")); err != nil {
						overlap++
					}
				}
			}
		}
		if time.Since(start) > 9*time.Minute {
			sc := leader.ServicePG("kingres_system")
			if rows, err := sc.Query(context.Background(), `SELECT standby_id, group_id, server_id, instance_id, coalesce(port, 0), state, needs_rebuild FROM kingres_cp.standby ORDER BY standby_id`); err == nil {
				for rows.Next() {
					var a, b, d, e int
					var s1, s2 string
					var nr bool
					_ = rows.Scan(&a, &b, &s1, &d, &e, &s2, &nr)
					lg("standby record %d: group %d server %s instance %d port %d state %s needsRebuild %v", a, b, s1, d, e, s2, nr)
				}
				rows.Close()
			}
			if rows, err := sc.Query(context.Background(), `SELECT substr(t::text, 1, 700) FROM kingres_cp.task t WHERE state IN ('running', 'paused', 'pending') OR id > (SELECT max(id) - 6 FROM kingres_cp.task) ORDER BY id DESC LIMIT 10`); err == nil {
				for rows.Next() {
					var s string
					_ = rows.Scan(&s)
					lg("task row: %s", s)
				}
				rows.Close()
			}
			for _, n := range c.Nodes {
				var keep []string
				for _, l := range strings.Split(n.Log(), "\n") {
					if strings.Contains(l, `"msg":"request"`) || strings.Contains(l, "internal exec") || strings.Contains(l, "standby: a call failed") || strings.Contains(l, "internal call failed") || strings.Contains(l, "task step failed") {
						continue
					}
					if strings.Contains(l, "standby") || strings.Contains(l, "task") || strings.Contains(l, "lease") || strings.Contains(l, "scheduler") || strings.Contains(l, "basebackup") || strings.Contains(l, "ERROR") || strings.Contains(l, "WARN") {
						keep = append(keep, l)
					}
				}
				if len(keep) > 90 {
					keep = keep[len(keep)-90:]
				}
				lg("log of node %d (standby, task, lease, scheduler lines):\n%s", n.Index, strings.Join(keep, "\n"))
			}
			t.Fatalf("the task did not settle (detail %v)", task["detail"])
		}
		time.Sleep(time.Second)
	}
	lg("preload task: %v %v | %v (a copy in progress was seen on %d reads while it ran)", task["state"], task["error"], task["detail"], overlap)
	for _, n := range c.Nodes {
		n.SetFaults(fault.Spec{})
	}
	if task["state"] == "failed" {
		er, _ := task["error"].(map[string]any)
		t.Fatalf("the preload change failed (retryable=%v): %v\n%s", er["retryable"], task["error"], leader.LogTail(3000))
	}
	for round := 0; task["state"] == "paused"; round++ {
		if round > 3 {
			t.Fatalf("the task is paused again and again: %v", task["detail"])
		}
		if d := fmt.Sprint(task["detail"]); !strings.Contains(d, "instance") || !strings.Contains(d, "group") || !strings.Contains(d, "server") {
			t.Errorf("the pause does not name the instance: %q", d)
		}
		waitStandbysFor(t, c, 2, 10*time.Minute)
		// The task goes on from where it paused (resumeTask).
		leader.Expect(200, "POST", fmt.Sprintf("/tasks/%v/resume", id), nil)
		task = settledTask(t, leader, id, 10*time.Minute)
		lg("repeated task: %v %v", task["state"], task["error"])
		if task["state"] == "failed" {
			t.Fatalf("the repeated task failed: %v", task["error"])
		}
	}
	waitStandbysFor(t, c, 2, 8*time.Minute)
	lg("every group has two standbys")
	until(t, 3*time.Minute, "every instance to run the new list", func() bool {
		behind, _ := preloadBehind(t, leader)
		return len(behind) == 0
	})
	if behind, n := preloadBehind(t, leader); len(behind) > 0 || n < 3*3 {
		t.Fatalf("%d instances are listed (want at least 9) and these are behind: %v", n, behind)
	}
	if missing := everyStandbyLoadsPgaudit(t, c, lg); missing > 0 {
		t.Fatalf("%d standby instance(s) run without the library", missing)
	}
	for d := range dirs() {
		if before[d] {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d, "kingres-managed.conf"))
		if err != nil || !strings.Contains(string(b), "pgaudit") {
			t.Errorf("%s: the file of a new standby has no library: %v", d, err)
		}
	}
	for _, n := range c.Nodes {
		psExec(t, n, "postgres", `DROP TABLE ballast`)
	}
}

// ballastExec runs one chunk of ballast; a connection that the server closes under a heavy insert is tried again on a new one (the chunk is only data to copy).
func ballastExec(t *testing.T, n *clustertest.Node, q string) {
	t.Helper()
	var err error
	for try := 0; try < 4; try++ {
		c := n.ServicePG("postgres")
		_, err = c.Exec(context.Background(), q)
		_ = c.Close(context.Background())
		if err == nil {
			return
		}
		t.Logf("node %d: ballast chunk: %v (try %d)", n.Index, err, try+1)
		time.Sleep(5 * time.Second)
	}
	t.Fatalf("node %d: %s: %v", n.Index, q, err)
}

// REGRESSION (the stalled copy): the read back of the preload change waits for the copy of a standby, and the leases of the unfinished tasks lapse meanwhile (the
// restart of the instance that holds the system database does that; here the leases are set into the past by the test). The tasks are then claimed again by the
// polling loop of the engine, which runs ONE task at a time and claims the oldest first: the preload change (older) before the standby task that makes the copy.
// A read back that waits inside its run kept the loop for the whole wait (30 minutes at most) and the copy was never made; since the wait ends the run (task.Later)
// the standby task is claimed meanwhile and the change ends done. The copy is held back by a fault (the first creation of a standby on every server waits 120 s),
// so that it is in progress when the leases lapse, and the default lease of the group is used.
func TestPreloadWaitingForACopyDoesNotKeepTheEngineFromMakingIt(t *testing.T) {
	if os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("REAL-EXTENSION TESTS SKIPPED: the installation of this run has no files of the bundled extensions of a release build (KINGRES_TEST_REAL_EXTENSIONS=1 is not set); the release gate runs this test with it")
	}
	start := time.Now()
	lg := func(f string, a ...any) { t.Logf("[+%5.1fs] "+f, append([]any{time.Since(start).Seconds()}, a...)...) }
	c := clustertest.Form(t, 3)
	waitStandbys(t, c, 1)
	leader := c.Leader()
	for _, n := range c.Nodes {
		n.SetFaults(fault.Spec{StandbyCreateDelaySeconds: 120})
	}
	request := map[string]any{"libraries": []string{"pgaudit"}, "restart": true, "acknowledgeDowntime": true}
	st, body := leader.Do("PUT", "/cluster/preload", request, nil)
	if st != 202 {
		t.Fatalf("PUT /cluster/preload: %d %v", st, body)
	}
	id := clustertest.TaskID(body)
	if st, task, _ := leader.DoH("PATCH", "/settings/cluster", map[string]any{"defaultReplicaCount": 2}, map[string]string{"Prefer": "respond-async"}); st != 202 {
		t.Fatalf("raising the replica count: %d %v", st, task)
	}
	until(t, 4*time.Minute, "the read back of the preload change to wait for a copy", func() bool {
		_, b := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
		return strings.HasPrefix(fmt.Sprint(b["detail"]), "Waiting for the copy")
	})
	lg("the read back waits for a copy")
	sc := leader.ServicePG("kingres_system")
	var epoch0 int64
	if err := sc.QueryRow(context.Background(), `SELECT lease_epoch FROM kingres_cp.task WHERE id = $1`, id).Scan(&epoch0); err != nil {
		t.Fatalf("the epoch of the task: %v", err)
	}
	var reconcile, reconcileEpoch int64
	if err := sc.QueryRow(context.Background(), `SELECT id, lease_epoch FROM kingres_cp.task WHERE kind = 'standby.reconcile' AND state = 'running' ORDER BY id DESC LIMIT 1`).Scan(&reconcile, &reconcileEpoch); err != nil {
		t.Fatalf("the standby task that makes the copy is not running: %v", err)
	}
	// The leases lapse: the polling loop claims the unfinished tasks again, the oldest first.
	until(t, 30*time.Second, "the preload change to be claimed again by the polling loop", func() bool {
		_, _ = sc.Exec(context.Background(), `UPDATE kingres_cp.task SET lease_expires_at = clock_timestamp() - interval '1 second' WHERE state = 'running' AND kind IN ('preload.update', 'standby.reconcile')`)
		var epoch int64
		if err := sc.QueryRow(context.Background(), `SELECT lease_epoch FROM kingres_cp.task WHERE id = $1`, id).Scan(&epoch); err != nil {
			return false
		}
		return epoch > epoch0
	})
	lg("the leases lapsed and the preload change was claimed again")
	// The property of the fix, independent of how long the copy takes on this machine: while the read back waits, the loop is free, so the standby task that
	// makes the copy is claimed again (its epoch grows) within a minute. A read back that holds the loop leaves it unclaimed.
	until(t, time.Minute, "the standby task that makes the copy to be claimed again by the polling loop", func() bool {
		var e int64
		if err := sc.QueryRow(context.Background(), `SELECT lease_epoch FROM kingres_cp.task WHERE id = $1`, reconcile).Scan(&e); err != nil {
			return false
		}
		return e > reconcileEpoch
	})
	lg("the standby task %d was claimed again", reconcile)
	// The change ends in 2.5 to 4 minutes (the copy, the restarts); a read back that holds the loop ended after about 6 minutes in the one run that was made of it.
	task := settledTask(t, leader, id, 12*time.Minute)
	for _, n := range c.Nodes {
		n.SetFaults(fault.Spec{})
	}
	lg("preload task: %v %v | %v", task["state"], task["error"], task["detail"])
	if task["state"] != "done" {
		rows, err := sc.Query(context.Background(), `SELECT standby_id, group_id, server_id, state FROM kingres_cp.standby ORDER BY standby_id`)
		if err == nil {
			for rows.Next() {
				var a, b int
				var s1, s2 string
				_ = rows.Scan(&a, &b, &s1, &s2)
				lg("standby record %d: group %d server %s state %s", a, b, s1, s2)
			}
			rows.Close()
		}
		t.Fatalf("the preload change ended %v: %v (the copy was not made while the change waited for it)", task["state"], task["error"])
	}
	waitStandbysFor(t, c, 2, 8*time.Minute)
	until(t, 3*time.Minute, "every instance to run the new list", func() bool {
		behind, _ := preloadBehind(t, leader)
		return len(behind) == 0
	})
	if missing := everyStandbyLoadsPgaudit(t, c, lg); missing > 0 {
		t.Fatalf("%d standby instance(s) run without the library", missing)
	}
}

// engineStacks makes the leader print its goroutines (SIGQUIT; the node ends) and returns the ones that are in the task engine, the standby leader or the preload
// code, with their frames: where the polling loop is when a task is not claimed.
func engineStacks(n *clustertest.Node) string {
	n.DumpGoroutines()
	var out []string
	for _, block := range strings.Split(n.Log(), "\n\ngoroutine ") {
		if !strings.Contains(block, "[") {
			continue
		}
		if strings.Contains(block, "internal/task.") || strings.Contains(block, "runEngineLoop") || strings.Contains(block, "internal/standby.") || strings.Contains(block, "internal/ops.(*Ops).stepPreload") {
			if len(block) > 9000 {
				block = block[:9000]
			}
			out = append(out, "goroutine "+block)
		}
	}
	return strings.Join(out, "\n\n")
}

// A task that is pending after the instance that holds the system database was restarted is claimed and run by the polling loop of the engine within seconds, whatever
// the state of the pooled connections of the engine (they were made before the restart). No ballast and no copy: the task is a standby.reconcile with nothing to do.
func TestTheEngineClaimsTasksAgainAfterTheSystemDatabaseRestarts(t *testing.T) {
	c := clustertest.Form(t, 3)
	leader := c.Leader()
	waitStandbys(t, c, 1)
	out := leader.Expect(200, "GET", "/this-server/instances", nil)
	items, _ := out["items"].([]any)
	if len(items) == 0 {
		t.Fatalf("the instances of the leader: %v", out)
	}
	home := fmt.Sprint(int64(items[0].(map[string]any)["id"].(float64)))
	for round := 1; round <= 3; round++ {
		st, b := leader.DoThroughRestart("POST", "/this-server/instances/"+home+"/restart", map[string]any{"force": true}, nil)
		if st != 202 {
			t.Fatalf("round %d: restarting instance %s: %d %v", round, home, st, b)
		}
		until(t, 3*time.Minute, "the system database to answer again", func() bool {
			cn, err := tryServiceConn(leader)
			if err != nil {
				return false
			}
			_ = cn.Close(context.Background())
			return true
		})
		sc := leader.ServicePG("kingres_system")
		var id int64
		for try := 0; try < 20; try++ {
			err := sc.QueryRow(context.Background(), `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, progress, created_at, updated_at, created_by)
				VALUES ('standby.reconcile', 'pending', 'replication', 'standbys', '{"Add": null, "Remove": null, "Resume": null, "Rebuild": null, "Register": null, "Replicas": 2}',
				'{"steps": [{"name": "Send the list of standbys to every server", "state": "pending"}, {"name": "standby.register_in_catalog", "state": "pending"}], "percent": 0}', now(), now(), 'test') RETURNING id`).Scan(&id)
			if err == nil {
				break
			}
			time.Sleep(2 * time.Second) // another reconcile task holds the subject for a moment
		}
		if id == 0 {
			t.Fatalf("round %d: no task could be made", round)
		}
		started := time.Now()
		until(t, 30*time.Second, fmt.Sprintf("round %d: the pending task %d to be claimed and finished", round, id), func() bool {
			var state string
			if err := sc.QueryRow(context.Background(), `SELECT state FROM kingres_cp.task WHERE id = $1`, id).Scan(&state); err != nil {
				return false
			}
			return state == "done" || state == "failed"
		})
		t.Logf("round %d: the task was claimed and ended after %.1fs", round, time.Since(started).Seconds())
	}
}

func tryServiceConn(n *clustertest.Node) (*pgx.Conn, error) {
	pw, err := os.ReadFile(filepath.Join(n.DataDir, "service-credentials"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return n.PG(ctx, "kingresd", strings.TrimSpace(string(pw)), "kingres_system")
}
