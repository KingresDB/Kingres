// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

// The helpers of the cluster tests of backup and restore (phase 22, design 26). These tests need the archive helper next to kingresd
// (KINGRES_BACKUP_HELPER, set by run-wsl-tests.sh when kingres-backup is staged, built with the tag kingres_testhooks) and the directory KINGRES_TEST_BACKUP_BASE for the
// repository. A test that does not find the helper skips with the reason, never passes.

type bkEnv struct {
	c      *clustertest.Cluster
	leader *clustertest.Node
	port   int
	pool   *x509.CertPool
	repo   int64
	dir    string
}

// bkN reads a JSON number.
func bkN(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}

func bkNeedHelper(t *testing.T) {
	t.Helper()
	h := os.Getenv("KINGRES_BACKUP_HELPER")
	if h == "" {
		t.Skip("KINGRES_BACKUP_HELPER is not set: kingres-backup is not staged next to kingresd")
	}
	if _, err := os.Stat(h); err != nil {
		t.Skipf("the archive helper %s is not there: %v", h, err)
	}
}

// bkCluster forms the three-server cluster of the failover tests (database fo with the distributed table items), makes a directory repository, switches
// backup on, takes the one restart and waits until the archive of every group has a first segment.
func bkCluster(t *testing.T) bkEnv { return bkClusterWith(t, nil) }

// bkClusterWith is bkCluster with a step that runs on the formed cluster before the repository is made (a test that needs a switchover before backup is on).
func bkClusterWith(t *testing.T, before func(c *clustertest.Cluster, leader *clustertest.Node, port int, pool *x509.CertPool)) bkEnv {
	t.Helper()
	bkNeedHelper(t)
	// The lease is long enough for the managers to be restarted by the claim step of a cluster restore: the lease watchdog stops a primary whose lease lapsed, and a restored
	// instance is started by the restore only (a production lease is longer than the restart of a kingresd that a unit makes).
	c, port, pool := foClusterWith(t, "-lease-duration", "30s", "-lease-renew", "4s", "-lease-margin", "6s")
	leader := c.Leader()
	bkClusters.Store(t, c)
	bkDumping.Store(false)
	t.Cleanup(func() { bkClusters.Delete(t) })
	if before != nil {
		before(c, leader, port, pool)
	}
	// The service accepts a directory only below its own data directory (design 8.3, K5), and every server of this test cluster has one of its own. The test builds of
	// kingresd and kingres-backup also accept the directory KINGRES_TEST_BACKUP_BASE (run-wsl-tests.sh sets it); the file system is the one of the data directories, so the
	// switch-on acknowledges it (acknowledgePlainDirectory).
	base := os.Getenv("KINGRES_TEST_BACKUP_BASE")
	if base == "" {
		t.Fatal("KINGRES_TEST_BACKUP_BASE is not set (run-wsl-tests.sh sets it)")
	}
	dir := filepath.Join(base, strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	st, repo := leader.DoThroughRestart("POST", "/backup/repositories", map[string]any{"name": "bk", "kind": "directory", "directory": dir, "acknowledgePlainDirectory": true}, nil)
	if st != 201 {
		t.Fatalf("creating the repository: %d %v", st, repo)
	}
	e := bkEnv{c: c, leader: leader, port: port, pool: pool, repo: bkN(repo["id"]), dir: dir}
	st, body := leader.DoThroughRestart("POST", "/backup/enable", map[string]any{"repositoryId": e.repo, "acknowledgeReload": true,
		"restorePointSchedule": map[string]any{"mode": "aroundBackupsOnly"}}, nil)
	if st != 202 {
		t.Fatalf("switching backup on: %d %v", st, body)
	}
	bkWaitTask(t, leader, clustertest.TaskID(body), 10*time.Minute)
	// A repository is probed only while the feature is on (409 backup_disabled before, as the contract says).
	bkWaitTask(t, leader, bkProbe(t, leader, e.repo), 5*time.Minute)
	// The one restart that archive_mode needs, offered by the restart card and taken by the administrator.
	st, body = leader.DoThroughRestart("POST", "/config/restarts", map[string]any{"acknowledgeDowntime": true}, nil)
	if st != 202 && st != 200 {
		t.Fatalf("the restart of the instances: %d %v", st, body)
	}
	if st == 202 {
		bkWaitTask(t, leader, clustertest.TaskID(body), 15*time.Minute)
	}
	// A lineage row of the catalogue exists only after the first backup or a rebuild (design 6.1), so the archive is looked at in the repository itself: a segment of
	// every group (one lineage for each server of the cluster, the group of the map included).
	until(t, 5*time.Minute, "the archive of every group to have a segment", func() bool {
		return len(bkArchiveTimelines(e.dir)) >= len(c.Nodes)
	})
	if before == nil {
		bkReviveWatchdogs(t, c)
	} else {
		// The watchdog lock of instance 1 is the one that bkReviveWatchdogs looks at: after a switchover the primary of the group is another instance, so it waits for the
		// archive to be active only.
		bkWaitArchiveActive(t, c)
	}
	return e
}

func bkProbe(t *testing.T, n *clustertest.Node, repo int64) any {
	t.Helper()
	st, body := n.DoThroughRestart("POST", fmt.Sprintf("/backup/repositories/%d/probe", repo), nil, nil)
	if st != 202 {
		t.Fatalf("the probe of the repository: %d %v", st, body)
	}
	return clustertest.TaskID(body)
}

// bkMaxWait is the longest a wait of these tests lasts: well under the 48 minutes of go test, so that a wait that never ends fails with its evidence (bkFailTask) and
// is not cut by the timeout of the test binary, which prints no log of the servers.
const bkMaxWait = 30 * time.Minute

// bkPauseGrace is how long a task may stay paused before bkWaitTask fails: a pause that a person does not resume never ends. A takeover that follows a killed executor
// may show a short pause first.
const bkPauseGrace = time.Minute

// bkClusters remembers the cluster of each test, so that a failed wait can report every node.
var bkClusters sync.Map // *testing.T -> *clustertest.Cluster

// bkDumping is set while a failed wait makes the servers print their goroutines (they end), so that bkKeepManagersUp does not start them again.
var bkDumping atomic.Bool

// bkWaitTask waits for a task to be done and fails with its error when it ends otherwise, when it stays paused for bkPauseGrace (a test that expects a pause uses
// bkWaitState and resumes the task first) or when it is not done after d (at most bkMaxWait). The state and the step are logged once a minute.
func bkWaitTask(t *testing.T, n *clustertest.Node, id any, d time.Duration) map[string]any {
	t.Helper()
	if d > bkMaxWait {
		d = bkMaxWait
	}
	start := time.Now()
	deadline := start.Add(d)
	var lastLog, pausedSince time.Time
	for {
		b := bkTaskRelog(n, id)
		switch b["state"] {
		case "done":
			return b
		case "failed":
			bkFailTask(t, n, id, b, fmt.Sprintf("ended failed: %v", b["error"]))
		case "paused":
			if pausedSince.IsZero() {
				pausedSince = time.Now()
				t.Logf("task %v is paused: %v", id, b)
			}
			if time.Since(pausedSince) >= bkPauseGrace {
				bkFailTask(t, n, id, b, fmt.Sprintf("stayed paused for %v and nothing resumes it", bkPauseGrace))
			}
		default:
			pausedSince = time.Time{}
		}
		if time.Since(lastLog) >= time.Minute {
			lastLog = time.Now()
			t.Logf("task %v after %v: state %v, step %q", id, time.Since(start).Round(time.Second), b["state"], bkRunningStep(b))
		}
		if time.Now().After(deadline) {
			bkFailTask(t, n, id, b, fmt.Sprintf("did not finish within %v", d))
		}
		time.Sleep(time.Second)
	}
}

// bkRunningStep names the step of a task that is not done yet ("" when none is known).
func bkRunningStep(task map[string]any) string {
	steps, _ := task["steps"].([]any)
	if steps == nil {
		pr, _ := task["progress"].(map[string]any)
		steps, _ = pr["steps"].([]any)
	}
	for _, s := range steps {
		m, _ := s.(map[string]any)
		if st, _ := m["state"].(string); st != "done" {
			name, _ := m["name"].(string)
			return name + " (" + st + ")"
		}
	}
	return ""
}

// bkFailTask fails the test with what it takes to judge a task that does not end: the task, the restores the API lists, the journal of the restore on every node, the
// watchdog locks, the goroutines and the log of every server (the servers print their goroutines and end, so this is the last thing a test does).
func bkFailTask(t *testing.T, n *clustertest.Node, id any, task map[string]any, why string) {
	t.Helper()
	var nodes []*clustertest.Node
	if c, ok := bkClusters.Load(t); ok {
		nodes = c.(*clustertest.Cluster).Nodes
	} else {
		nodes = []*clustertest.Node{n}
	}
	var sb strings.Builder
	tj, _ := json.Marshal(task)
	fmt.Fprintf(&sb, "task %v %s\ntask: %s\n", id, why, tj)
	for _, nd := range nodes {
		// bounded: a node that does not answer would hold the call for the client timeout (minutes); the call is left behind after 10 s
		type answer struct {
			st int
			rs map[string]any
		}
		ch := make(chan answer, 1)
		go func() { st, rs := nd.Do("GET", "/backup/restores", nil, nil); ch <- answer{st, rs} }()
		select {
		case a := <-ch:
			rj, _ := json.Marshal(a.rs)
			fmt.Fprintf(&sb, "node %d: GET /backup/restores %d %s\n", nd.Index, a.st, rj)
		case <-time.After(10 * time.Second):
			fmt.Fprintf(&sb, "node %d: GET /backup/restores: no answer in 10s\n", nd.Index)
		}
		jb, err := os.ReadFile(filepath.Join(nd.DataDir, "restore", "journal.json"))
		fmt.Fprintf(&sb, "node %d: restore journal (%v): %s\n", nd.Index, err, jb)
		fmt.Fprintf(&sb, "node %d: kingresd running %v, watchdog lock held %v\n", nd.Index, nd.Running(), lease.LockHeld(filepath.Join(nd.DataDir, "lease", "watchdog.1.lock")))
	}
	bkDumping.Store(true)
	for _, nd := range nodes {
		nd.DumpGoroutines()
	}
	for _, nd := range nodes {
		fmt.Fprintf(&sb, "node %d: log tail (with the goroutine dump):\n%s\n", nd.Index, nd.LogTail(40000))
	}
	t.Fatal(sb.String())
}

// bkTaskRelog reads a task and, when it cannot be read (the restored system database holds the sessions of the restore point), signs in again and reads it once more.
func bkTaskRelog(n *clustertest.Node, id any) map[string]any {
	b := bkTask(n, id)
	if _, ok := b["state"]; !ok {
		if n.Login(clustertest.AdminUser, clustertest.AdminPass) {
			b = bkTask(n, id)
		}
	}
	return b
}

// bkTask reads a task.
func bkTask(n *clustertest.Node, id any) map[string]any {
	_, b := n.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
	return b
}

// bkWaitState waits until the task is in one of the states.
func bkWaitState(t *testing.T, n *clustertest.Node, id any, d time.Duration, states ...string) map[string]any {
	t.Helper()
	var last map[string]any
	if d > bkMaxWait {
		d = bkMaxWait
	}
	var lastLog time.Time
	until(t, d, fmt.Sprintf("task %v to be %v", id, states), func() bool {
		last = bkTaskRelog(n, id)
		s, _ := last["state"].(string)
		if time.Since(lastLog) >= time.Minute {
			lastLog = time.Now()
			t.Logf("task %v waited for %v: state %v, step %q", id, states, s, bkRunningStep(last))
		}
		for _, w := range states {
			if s == w {
				return true
			}
		}
		return false
	})
	return last
}

// bkStep says the state of the step of a task whose name starts with the prefix ("" when there is none).
func bkStep(task map[string]any, prefix string) string {
	steps, _ := task["steps"].([]any)
	if steps == nil {
		// the task of the API carries its steps in progress.steps
		pr, _ := task["progress"].(map[string]any)
		steps, _ = pr["steps"].([]any)
	}
	for _, s := range steps {
		m, _ := s.(map[string]any)
		if name, _ := m["name"].(string); strings.HasPrefix(name, prefix) {
			st, _ := m["state"].(string)
			return st
		}
	}
	return ""
}

// bkRun starts a backup run of the kind and waits for it; it returns the label of the newest backup.
func bkRun(t *testing.T, e bkEnv, kind string) string {
	t.Helper()
	st, body := e.leader.DoThroughRestart("POST", "/backup/runs", map[string]any{"kind": kind, "repositoryId": e.repo}, nil)
	if st != 202 {
		t.Fatalf("the %s backup: %d %v", kind, st, body)
	}
	bkWaitTask(t, e.leader, clustertest.TaskID(body), 20*time.Minute)
	bs := bkBackups(t, e.leader)
	if len(bs) == 0 {
		t.Fatal("no backup is listed after the run")
	}
	label, _ := bs[0]["label"].(string)
	return label
}

// bkBackups lists the backups, the newest first as the API gives them.
func bkBackups(t *testing.T, n *clustertest.Node) []map[string]any {
	t.Helper()
	b := n.Expect(200, "GET", "/backup/backups", nil)
	return bkItems(b)
}

func bkItems(b map[string]any) []map[string]any {
	var out []map[string]any
	items, _ := b["items"].([]any)
	for _, i := range items {
		if m, ok := i.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// bkPoint takes a restore point and returns its id and name.
func bkPoint(t *testing.T, e bkEnv) (int64, string) {
	t.Helper()
	st, body := e.leader.DoThroughRestart("POST", "/backup/restore-points", map[string]any{"repositoryId": e.repo}, nil)
	if st != 202 {
		t.Fatalf("the restore point: %d %v", st, body)
	}
	bkWaitTask(t, e.leader, clustertest.TaskID(body), 5*time.Minute)
	pts := bkItems(e.leader.Expect(200, "GET", "/backup/restore-points", nil))
	var id int64
	var name string
	for _, p := range pts {
		if p["state"] == "taken" && bkN(p["id"]) > id {
			id, name = bkN(p["id"]), p["name"].(string)
		}
	}
	if id == 0 {
		t.Fatalf("no restore point was taken: %v", pts)
	}
	return id, name
}

// bkRows counts the rows of fo.items as the service sees them.
func bkRows(t *testing.T, n *clustertest.Node, table string) int {
	t.Helper()
	ctx := context.Background()
	c := n.ServicePG("fo")
	defer func() { _ = c.Close(ctx) }()
	var k int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&k); err != nil {
		t.Fatalf("counting %s: %v", table, err)
	}
	return k
}

// bkInsert adds the rows from..to-1 to items through the service connection.
func bkInsert(t *testing.T, n *clustertest.Node, from, to int64) {
	t.Helper()
	ctx := context.Background()
	c := n.ServicePG("fo")
	defer func() { _ = c.Close(ctx) }()
	if _, err := c.Exec(ctx, `INSERT INTO items SELECT g, 'bk' FROM generate_series($1::bigint, $2::bigint) g`, from, to-1); err != nil {
		t.Fatalf("inserting rows: %v", err)
	}
}

// bkPlan plans a restore and returns the plan.
func bkPlan(t *testing.T, n *clustertest.Node, req map[string]any) map[string]any {
	t.Helper()
	st, plan := n.DoThroughRestart("POST", "/backup/restores/plan", req, nil)
	if st != 200 {
		t.Fatalf("the plan of %v: %d %v", req, st, plan)
	}
	return plan
}

// bkStart starts a restore from its plan with every acknowledgement and the typed confirmation, and returns the status and the answer.
func bkStart(n *clustertest.Node, req map[string]any, plan map[string]any, confirm map[string]any) (int, map[string]any) {
	body := map[string]any{"planDigest": plan["digest"], "confirm": confirm, "acknowledgeDataLoss": true, "acknowledgeDowntime": true,
		"acknowledgeLedger": true, "acknowledgeSequences": true, "acknowledgeStandbys": true}
	for k, v := range req {
		body[k] = v
	}
	return n.DoThroughRestart("POST", "/backup/restores", body, nil)
}

// bkClusterRestore plans and starts the restore of the cluster to a restore point and returns the task and the plan.
func bkClusterRestore(t *testing.T, e bkEnv, point int64) (any, map[string]any) {
	t.Helper()
	req := map[string]any{"kind": "cluster", "target": map[string]any{"type": "restorePoint", "restorePointId": point}, "repositoryId": e.repo}
	plan := bkPlan(t, e.leader, req)
	name, _ := plan["restorePoint"].(string)
	st, body := bkStart(e.leader, req, plan, map[string]any{"word": "restore", "clusterName": "multi", "restorePoint": name})
	if st != 202 {
		t.Fatalf("starting the restore of the cluster: %d %v", st, body)
	}
	bkKeepManagersUp(t, e.c)
	return clustertest.TaskID(body), plan
}

// bkKeepManagersUp does what the unit does on a server (Restart=always): a kingresd that exited by itself is started again. The claim step of a cluster restore asks every
// kingresd to exit so that the leader takes over (design 13.2 step 10), and a test cluster has no unit. A kingresd that the test killed (Kill forgets the process) is not
// started here.
func bkKeepManagersUp(t *testing.T, c *clustertest.Cluster) {
	t.Helper()
	stop := make(chan struct{})
	exited := make(chan struct{})
	// the cleanup waits for the loop, which logs: a test must not log after it has ended
	t.Cleanup(func() { close(stop); <-exited })
	go func() {
		defer close(exited)
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Second):
			}
			for _, n := range c.Nodes {
				if bkDumping.Load() {
					return
				}
				if n.Running() && n.WaitExit(0) {
					t.Logf("node %d: kingresd exited by itself; starting it again (as the unit does)", n.Index)
					n.StartForExit()
				}
			}
		}
	}()
}

// bkRestoreOf finds the restore that the task belongs to.
func bkRestoreOf(t *testing.T, n *clustertest.Node, task any) map[string]any {
	t.Helper()
	var lastSt int
	var lastBody map[string]any
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		st, b := n.Do("GET", "/backup/restores", nil, nil)
		lastSt, lastBody = st, b
		if st == 401 {
			// the restored system database holds the sessions of the restore point
			n.Login(clustertest.AdminUser, clustertest.AdminPass)
		}
		if st != 200 {
			continue
		}
		for _, r := range bkItems(b) {
			if fmt.Sprint(r["taskId"]) == fmt.Sprint(task) {
				return r
			}
		}
	}
	t.Fatalf("no restore of task %v: the last answer was %d %v", task, lastSt, lastBody)
	return nil
}

// bkRelogin signs the administrator in on every server again: the restored system database holds the sessions of the restore point.
func bkRelogin(t *testing.T, c *clustertest.Cluster) {
	t.Helper()
	for _, n := range c.Nodes {
		until(t, 3*time.Minute, fmt.Sprintf("the administrator to sign in on node %d", n.Index), func() bool {
			return n.Login(clustertest.AdminUser, clustertest.AdminPass)
		})
	}
}

// bkAsRole runs f with the session of an ordinary role on the node and puts the administrator's session back.
func bkAsRole(t *testing.T, n *clustertest.Node, user, pass string, f func()) {
	t.Helper()
	admin := n.Token
	if !n.Login(user, pass) {
		t.Fatalf("the role %s cannot sign in", user)
	}
	defer func() { n.Token = admin }()
	f()
}

// bkArchiveTimelines reads the layout of a directory repository (design 8.1, archive/<group>-<system identifier>/<timeline>/<name>) and gives, for each lineage
// that holds at least one segment, the number of timelines that do.
func bkArchiveTimelines(repoDir string) map[string]int {
	out := map[string]int{}
	lins, _ := os.ReadDir(filepath.Join(repoDir, "archive"))
	for _, l := range lins {
		tls, _ := os.ReadDir(filepath.Join(repoDir, "archive", l.Name()))
		for _, tl := range tls {
			files, _ := os.ReadDir(filepath.Join(repoDir, "archive", l.Name(), tl.Name()))
			for _, f := range files {
				if !strings.HasSuffix(f.Name(), ".history") && !strings.HasSuffix(f.Name(), ".tmp") {
					out[l.Name()]++
					break
				}
			}
		}
	}
	return out
}

// bkReviveWatchdogs: the lease watchdog of a primary ends when its instance is stopped (cmd/kingres-watchdog). Since 0.3.1 (ADR 0064) the instance manager's start
// hook starts it again at once, and the lease manager ensures it after every successful lease round (internal/lease acquired, afterAcquired), not only at acquisition,
// so a gap lasts at most one renewal. The revive still guards against the window of that renewal and against a group that was not enforced at the restart: setup waits
// until every node has held its lock for 20 seconds in a row, and a node without one gets its kingresd restarted (which adopts the lease and starts the watchdog), so
// that the cluster is as a failover test expects it (otherwise a failover or switchover is refused with cluster_inconsistent, no watchdog).
// bkWaitArchiveActive waits until the overview says the archive is active (the restart is over).
func bkWaitArchiveActive(t *testing.T, c *clustertest.Cluster) {
	t.Helper()
	until(t, 10*time.Minute, "the archive to be active", func() bool {
		st, o := c.Leader().Do("GET", "/backup", nil, nil)
		if st != 200 {
			return false
		}
		a, _ := o["archiving"].(map[string]any)
		return a != nil && a["state"] == "active"
	})
}

func bkReviveWatchdogs(t *testing.T, c *clustertest.Cluster) {
	t.Helper()
	// The restart is over when the overview says the archive is active, and a watchdog that was alive before can still end when its own instance restarts, so the locks are
	// looked at until every one has been held for 20 seconds in a row.
	bkWaitArchiveActive(t, c)
	stableSince := time.Time{}
	for deadline := time.Now().Add(10 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		all := true
		for _, n := range c.Nodes {
			lock := filepath.Join(n.DataDir, "lease", "watchdog.1.lock")
			if lease.LockHeld(lock) {
				continue
			}
			all = false
			t.Logf("node %d has no watchdog after the restart of its instances; restarting kingresd", n.Index)
			n.Stop()
			n.Start()
			until(t, 2*time.Minute, fmt.Sprintf("node %d to take a sign-in again", n.Index), func() bool { return n.Login(clustertest.AdminUser, clustertest.AdminPass) })
			until(t, 2*time.Minute, fmt.Sprintf("the watchdog of node %d", n.Index), func() bool { return lease.LockHeld(lock) })
		}
		if !all {
			stableSince = time.Time{}
			continue
		}
		if stableSince.IsZero() {
			stableSince = time.Now()
		}
		if time.Since(stableSince) >= 20*time.Second {
			return
		}
	}
	t.Fatal("the lease watchdogs of the primaries did not settle")
}

// bkLogWatchdogs logs, for every node, whether the lease watchdog lock is held and how long it took to be held (up to a minute) after a restore, without any revive of
// the test: the lease manager ensures the watchdog of an enforced group after every successful round (internal/lease acquired), so a lock must appear within a renewal.
// It only logs: a node without a lock is a finding for the loop runs, not a failure of the restore test.
func bkLogWatchdogs(t *testing.T, c *clustertest.Cluster) {
	t.Helper()
	start := time.Now()
	for _, n := range c.Nodes {
		lock := filepath.Join(n.DataDir, "lease", "watchdog.1.lock")
		for !lease.LockHeld(lock) && time.Since(start) < time.Minute {
			time.Sleep(time.Second)
		}
		t.Logf("after the restore node %d: watchdog lock held %v (after %v)", n.Index, lease.LockHeld(lock), time.Since(start).Round(time.Second))
	}
}

// bkLocal adds the rows from..to-1 to the local table t of a database (made when it is not there) through the service connection of the node: a local table lives on
// the group of the instance the connection reaches, the group of the leader.
func bkLocal(t *testing.T, n *clustertest.Node, db, table string, from, to int64) {
	t.Helper()
	ctx := context.Background()
	c := n.ServicePG(db)
	defer func() { _ = c.Close(ctx) }()
	if _, err := c.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+table+` (id bigint PRIMARY KEY, v text)`); err != nil {
		t.Fatalf("making %s: %v", table, err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO `+table+` SELECT g, 'bk' FROM generate_series($1::bigint, $2::bigint) g`, from, to-1); err != nil {
		t.Fatalf("inserting rows: %v", err)
	}
}

// bkRowsIn counts the rows of a table of a database.
func bkRowsIn(t *testing.T, n *clustertest.Node, db, table string) int {
	t.Helper()
	ctx := context.Background()
	c := n.ServicePG(db)
	defer func() { _ = c.Close(ctx) }()
	var k int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&k); err != nil {
		t.Fatalf("counting %s.%s: %v", db, table, err)
	}
	return k
}

// bkJournalDone says which parts of a cluster restore the journal on the data directory of a server shows as done. While the system database is stopped (the part of the
// restore between the stop and the promotion of the map group) no task can be read through the API, and the journal on the disk is the only record of the restore.
func bkJournalDone(n *clustertest.Node) map[string]bool {
	done := map[string]bool{}
	b, err := os.ReadFile(filepath.Join(n.DataDir, "restore", "journal.json"))
	if err != nil {
		return done
	}
	var j struct {
		Steps []struct {
			Name string `json:"name"`
			Done bool   `json:"done"`
		} `json:"steps"`
	}
	if json.Unmarshal(b, &j) != nil {
		return done
	}
	for _, s := range j.Steps {
		if s.Done {
			done[s.Name] = true
		}
	}
	return done
}
