// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
)

// Phase 20, the move of the WAL of a server on a cluster (design sections 9 and 17, test plan "WAL move"): the happy path under a write load with the
// downtime measured (E10), and a kill of kingresd at the points of the state machine (walmove.Fault names, the fault file's walMoveExitPoint), with the
// local recovery at the next start and the resume of the task.
//
// The root /var/lib/kingres/wal must be a mount point of its own on every server, and every kingresd of one machine needs a root of its own: these tests
// run only in the container of the WAL tests (KW_WALBASE names the directory of the volume, and KINGRESD_BIN is the wrapper that gives each kingresd its
// own mount namespace with a bind mount of KW_WALBASE/n<index> at the root). Elsewhere they skip.

const wmRoot = "/var/lib/kingres/wal"

func wmRequire(t *testing.T) {
	t.Helper()
	if os.Getenv("KW_WALBASE") == "" {
		t.Skip("KW_WALBASE is not set: the WAL root needs a mount of its own per server (the container of the WAL tests)")
	}
}

type wmEnv struct {
	c      *clustertest.Cluster
	port   int
	leader *clustertest.Node
	old    *clustertest.Node // the server whose WAL moves
	w      *foWriters
	e      swEnv
}

// wmCluster forms three servers, one standby per group, hands the primary of the victim server away (a primary with a ready standby is never moved), and
// starts the writers. durability is the durability of the database fo ("" is the default, sync).
func wmCluster(t *testing.T, durability string) wmEnv {
	t.Helper()
	wmRequire(t)
	c, port, pool := foClusterWith(t, "-lease-duration", "12s", "-lease-renew", "2s", "-lease-margin", "3s")
	leader := c.Leader()
	if durability != "" {
		st, body := leader.Do("PATCH", "/databases/fo", map[string]any{"replication": map[string]any{"durability": durability}}, nil)
		if st != 200 {
			t.Fatalf("durability %s: %d %v", durability, st, body)
		}
	}
	g, old, nw := foVictim(t, c)
	waitFacts(t, leader, g)
	w := startFoWriters(c.Nodes, port, pool)
	until(t, time.Minute, "rows acknowledged before the switchover", func() bool { return w.count() > 40 })
	e := swEnv{c, port, pool, leader, g, old, nw, w}
	id := swRequest(t, leader, old, nw, g)
	swWait(t, e, id, 8*time.Minute)
	until(t, 8*time.Minute, "the standbys of every group to stream again", func() bool {
		top := topology(t, leader)
		if len(top) < len(c.Nodes) {
			return false
		}
		for _, v := range top {
			if len(v) != 1 || streamingCount(v) != 1 {
				return false
			}
		}
		return true
	})
	// Warm-up and the part of the move are off in a new cluster.
	st, body := leader.Do("PATCH", "/warmup/settings", map[string]any{"enabled": true, "walMove": map[string]any{"enabled": true, "orphanMinutes": 2}}, nil)
	if st != 200 {
		t.Fatalf("switching the WAL move on: %d %v", st, body)
	}
	return wmEnv{c, port, leader, old, w, e}
}

func (m wmEnv) dirState(t *testing.T) map[string]any {
	t.Helper()
	st, body := m.leader.Do("GET", "/servers/"+m.old.Host+"/wal-directory", nil, nil)
	if st != 200 {
		t.Fatalf("GET wal-directory: %d %v", st, body)
	}
	return body
}

// layout returns the link target of each instance of the victim server by instance id ("" is a plain directory).
func (m wmEnv) layout(t *testing.T) map[int]string {
	t.Helper()
	out := map[int]string{}
	ins, _ := m.dirState(t)["instances"].([]any)
	for _, i := range ins {
		im := i.(map[string]any)
		lt, _ := im["linkTarget"].(string)
		if lt != "" && im["marker"] != "ok" {
			t.Errorf("instance %v has the link %s and the marker %v", im["instanceId"], lt, im["marker"])
		}
		out[int(im["instanceId"].(float64))] = lt
	}
	return out
}

func (m wmEnv) startMove(t *testing.T) (any, int, map[string]any) {
	t.Helper()
	st, resp := m.leader.DoThroughRestart("POST", "/servers/"+m.old.Host+"/wal-directory/move",
		map[string]any{"directory": wmRoot, "acknowledgeDowntime": true}, nil)
	if st != 202 {
		return nil, st, resp
	}
	return clustertest.TaskID(resp), st, resp
}

// settle drives the task to its end: a paused task is resumed once the victim's kingresd answers, as an operator does.
func (m wmEnv) settle(t *testing.T, id any, d time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(d)
	resumed := 0
	for {
		body := foWaitTask(t, m.leader, id, time.Until(deadline), "done", "failed", "paused")
		if body["state"] != "paused" {
			return body
		}
		if !m.old.Running() {
			t.Fatalf("the task is paused and the victim's kingresd is not running: %v", body)
		}
		until(t, 3*time.Minute, "the victim's kingresd to answer", func() bool { st, _ := m.old.Do("GET", "/healthz", nil, nil); return st == 200 })
		st, r := m.leader.Do("POST", fmt.Sprintf("/tasks/%v/resume", id), nil, nil)
		resumed++
		t.Logf("the task %v was paused (%v); resume %d answered %d %v", id, body["error"], resumed, st, r)
		if time.Now().After(deadline) || resumed > 12 {
			t.Fatalf("the task does not leave the pause: %v", body)
		}
		time.Sleep(5 * time.Second)
	}
}

// walLog is the part of the victim's log that concerns the move (the alerts and the internal calls are left out).
func (m wmEnv) walLog() string {
	var out []string
	for _, l := range strings.Split(m.old.Log(), "\n") {
		if strings.Contains(l, "updating alerts") || strings.Contains(l, "internal exec") {
			continue
		}
		if strings.Contains(l, "wal") || strings.Contains(l, "move") || strings.Contains(l, "\"ERROR\"") || strings.Contains(l, "\"WARN\"") {
			if len(l) > 400 {
				l = l[:400]
			}
			out = append(out, l)
		}
	}
	if len(out) > 60 {
		out = out[len(out)-60:]
	}
	return strings.Join(out, "\n")
}

// healthy checks what must hold at any quiet moment: every standby streams, the writers go on, and (after Stop) no acknowledged row is lost.
func (m wmEnv) healthy(t *testing.T) {
	t.Helper()
	until(t, 8*time.Minute, "the standbys of every group to stream", func() bool {
		top := topology(t, m.leader)
		if len(top) < len(m.c.Nodes) {
			return false
		}
		for _, v := range top {
			if len(v) != 1 || streamingCount(v) != 1 {
				return false
			}
		}
		return true
	})
	before := m.w.count()
	until(t, 2*time.Minute, "writes after the move ("+m.w.lastError()+")", func() bool { return m.w.count() > before+20 })
}

// finish stops the writers, reads every acknowledged row back through every entry point, and logs the longest pause of each writer.
func (m wmEnv) finish(t *testing.T) {
	t.Helper()
	acked := m.w.Stop()
	prim, _ := primaryOf(t, m.leader)
	hosts := map[string]bool{}
	for _, h := range prim {
		hosts[h] = true
	}
	for _, n := range m.c.Nodes {
		if !hosts[n.Host] {
			continue // it hosts no primary (the victim after the switchover, or a server a test handed its primary away from): its entry point forwards
		}
		have := foReadIDs(t, n, m.port, m.e.pool)
		for id := range acked {
			if !have[id] {
				t.Errorf("acknowledged row %d is missing when read through %s", id, n.Host)
				break
			}
		}
	}
	byWriter := map[int64][]time.Time{}
	for id, at := range acked {
		byWriter[id/1_000_000] = append(byWriter[id/1_000_000], at)
	}
	for wr, ts := range byWriter {
		sort.Slice(ts, func(i, j int) bool { return ts[i].Before(ts[j]) })
		var worst time.Duration
		for i := 1; i < len(ts); i++ {
			if d := ts[i].Sub(ts[i-1]); d > worst {
				worst = d
			}
		}
		t.Logf("writer %d: %d rows, the longest pause between two acknowledged rows %v", wr, len(ts), worst.Round(time.Millisecond))
	}
	if t.Failed() {
		t.Logf("victim log: %s", m.walLog())
	}
}

func (m wmEnv) allMoved(t *testing.T) {
	t.Helper()
	l := m.layout(t)
	if len(l) < 2 {
		t.Fatalf("the victim has %d instances, want at least 2: %v", len(l), l)
	}
	for id, lt := range l {
		if !strings.HasPrefix(lt, wmRoot+"/") {
			t.Errorf("instance %d: the WAL is %q, want a directory below %s", id, lt, wmRoot)
		}
	}
}

func (m wmEnv) nothingMoved(t *testing.T) {
	t.Helper()
	for id, lt := range m.layout(t) {
		if lt != "" {
			t.Errorf("instance %d: the WAL is %q after a rollback, want its own directory", id, lt)
		}
	}
}

// W-M: the happy path under a write load (E10: the pause of the writers is logged).
func testWalMoveHappyPath(t *testing.T, durability string) {
	m := wmCluster(t, durability)
	m.nothingMoved(t)
	id, st, resp := m.startMove(t)
	if id == nil {
		t.Fatalf("moveWalDirectory: %d %v\n%s", st, resp, m.leader.LogTail(3000))
	}
	started := time.Now()
	body := m.settle(t, id, 15*time.Minute)
	if body["state"] != "done" {
		t.Fatalf("the move ended %v: %v\n%s", body["state"], body["error"], m.old.LogTail(6000))
	}
	t.Logf("the move took %v", time.Since(started).Round(time.Second))
	m.allMoved(t)
	m.healthy(t)
	m.finish(t)
}

func TestWalMoveHappyPathSync(t *testing.T)      { testWalMoveHappyPath(t, "") }
func TestWalMoveHappyPathSyncApply(t *testing.T) { testWalMoveHappyPath(t, "syncApply") }

// advance brings the task on after a restart of the victim: a paused task is resumed (as an operator does), a task that failed (the local recovery rolled
// the move back) is asked for again. It returns the id of the task that now runs, or the same id when the task is done.
func (m wmEnv) advance(t *testing.T, id any) any {
	t.Helper()
	body := foWaitTask(t, m.leader, id, 5*time.Minute, "paused", "failed", "done")
	switch body["state"] {
	case "paused":
		until(t, 3*time.Minute, "the victim's kingresd to answer", func() bool { st, _ := m.old.Do("GET", "/healthz", nil, nil); return st == 200 })
		st, r := m.leader.Do("POST", fmt.Sprintf("/tasks/%v/resume", id), nil, nil)
		t.Logf("the task %v was paused (%v); the resume answered %d %v", id, body["error"], st, r)
	case "failed":
		nid, st, resp := m.startMove(t)
		if nid == nil {
			t.Fatalf("the move again after %v: %d %v", body["error"], st, resp)
		}
		t.Logf("the task %v failed (%v); the move asked again is task %v", id, body["error"], nid)
		return nid
	}
	return id
}

// crash kills kingresd of the victim at the points one after the other (the fault file, walmove.Fault names): the first during the move that it
// starts, each next one after a restart and the resume of the task (a point of the recovery, "recover:...", during the start itself). Then it restarts
// the victim with the faults removed and drives the task to its end. It returns the final task.
func (m wmEnv) crash(t *testing.T, points ...string) map[string]any {
	t.Helper()
	var id any
	for i, p := range points {
		m.old.SetFaults(fault.Spec{WalMoveExitPoint: p})
		switch {
		case i == 0:
			var st int
			var resp map[string]any
			if id, st, resp = m.startMove(t); id == nil {
				t.Fatalf("moveWalDirectory at %s: %d %v\n%s", p, st, resp, m.leader.LogTail(3000))
			}
		case strings.HasPrefix(p, "recover:"):
			m.old.StartForExit()
		default:
			m.old.Start()
			// The leader's task may go on at once (it polls the server): the victim then reaches the point on its own, with no help of the test.
			if !m.old.WaitExit(30 * time.Second) {
				id = m.advance(t, id)
			} else {
				t.Logf("kingresd of the victim ended at %q on its own after the restart", p)
				continue
			}
		}
		if !m.old.WaitExit(4 * time.Minute) {
			_, tb := m.leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
			t.Fatalf("kingresd of the victim did not end at %q; the task: %v\n%s", p, tb, m.walLog())
		}
		t.Logf("kingresd of the victim ended at %q", p)
	}
	m.old.Heal()
	m.old.Start()
	return m.settle(t, id, 20*time.Minute)
}

// rolledBack runs a crash at points that the local recovery rolls back (the task then fails with wal_move_rolled_back), and checks that nothing moved and that
// the cluster is whole.
func (m wmEnv) rolledBack(t *testing.T, points ...string) {
	t.Helper()
	body := m.crash(t, points...)
	t.Logf("the task after %v: %v %v", points, body["state"], body["error"])
	if body["state"] == "done" {
		// A move that the resume completed is correct too (the instance was stopped and the files were consistent): then the move is the whole.
		m.allMoved(t)
	} else {
		m.nothingMoved(t)
	}
	m.healthy(t)
}

func allBelowRoot(l map[int]string) bool {
	for _, lt := range l {
		if !strings.HasPrefix(lt, wmRoot+"/") {
			return false
		}
	}
	return len(l) > 0
}

// complete asks for the move once more when something is left to move, and checks the whole at the end.
func (m wmEnv) complete(t *testing.T) {
	t.Helper()
	if !allBelowRoot(m.layout(t)) {
		id, st, resp := m.startMove(t)
		if id == nil {
			t.Fatalf("the move to its end: %d %v\n%s", st, resp, m.walLog())
		}
		if b := m.settle(t, id, 15*time.Minute); b["state"] != "done" {
			t.Fatalf("the move to its end ended %v: %v\n%s", b["state"], b["error"], m.walLog())
		}
	}
	m.allMoved(t)
	m.healthy(t)
}

// W-M, before the point of no return: the state machine is cut at each phase and in the copy and the swap; the local recovery puts the old directory
// back, the move is asked again, and in the end the whole move works.
func testWalMoveCrashBefore(t *testing.T, durability string) {
	m := wmCluster(t, durability)
	for _, p := range []string{"before:stopped", "copy:1", "before:swapping", "swap:renamed"} {
		t.Run(strings.ReplaceAll(p, ":", "-"), func(t *testing.T) { m.rolledBack(t, p) })
		if t.Failed() {
			break
		}
	}
	if !t.Failed() {
		m.complete(t)
	}
	m.finish(t)
}

func TestWalMoveCrashBeforeThePointOfNoReturnSync(t *testing.T) { testWalMoveCrashBefore(t, "") }
func TestWalMoveCrashBeforeThePointOfNoReturnSyncApply(t *testing.T) {
	testWalMoveCrashBefore(t, "syncApply")
}

// W-M, after the point of no return: the first instance is cut at the first point and the second at the second one (each after a restart and the resume of
// the task); the instance is started on the new directory and the cleanup is finished, by the recovery or by the resumed task.
func testWalMoveCrashAfter(t *testing.T, durability string, points ...string) {
	m := wmCluster(t, durability)
	body := m.crash(t, points...)
	t.Logf("the task after %v: %v %v", points, body["state"], body["error"])
	if body["state"] != "done" {
		t.Fatalf("the move ended %v: %v\n%s", body["state"], body["error"], m.walLog())
	}
	m.complete(t)
	m.finish(t)
}

func TestWalMoveCrashAfterThePointOfNoReturnSync(t *testing.T) {
	testWalMoveCrashAfter(t, "", "before:starting", "before:started")
}
func TestWalMoveCrashAfterTheStartSync(t *testing.T) {
	testWalMoveCrashAfter(t, "", "before:cleanup", "before:remove-state")
}
func TestWalMoveCrashAfterThePointOfNoReturnSyncApply(t *testing.T) {
	testWalMoveCrashAfter(t, "syncApply", "before:starting", "before:started")
}
func TestWalMoveCrashAfterTheStartSyncApply(t *testing.T) {
	testWalMoveCrashAfter(t, "syncApply", "before:cleanup", "before:remove-state")
}

// A second crash in the local recovery itself, both ways: during the rollback, and during the finish after the point of no return.
func testWalMoveCrashInTheRecovery(t *testing.T, durability string) {
	m := wmCluster(t, durability)
	t.Run("rollback", func(t *testing.T) { m.rolledBack(t, "copy:1", "recover:rollback") })
	if !t.Failed() {
		t.Run("finish", func(t *testing.T) {
			body := m.crash(t, "before:starting", "recover:finish")
			t.Logf("the task after the crash in the finish: %v %v", body["state"], body["error"])
			m.healthy(t)
		})
	}
	if !t.Failed() {
		m.complete(t)
	}
	m.finish(t)
}

func TestWalMoveCrashInTheRecoverySync(t *testing.T) { testWalMoveCrashInTheRecovery(t, "") }
func TestWalMoveCrashInTheRecoverySyncApply(t *testing.T) {
	testWalMoveCrashInTheRecovery(t, "syncApply")
}

// 3.20 (e): switching Warm-up (and the part of the move) off while a move has stopped its instance changes nothing for the move: it goes on to its end,
// its card (getWalDirectory) stays reachable, and a new request is refused with warmup_disabled.
func TestWalMoveEndsWhenWarmupIsSwitchedOffDuringTheMove(t *testing.T) {
	m := wmCluster(t, "")
	id, st, resp := m.startMove(t)
	if id == nil {
		t.Fatalf("moveWalDirectory: %d %v", st, resp)
	}
	until(t, 2*time.Minute, "the move to be under way on the server", func() bool { return m.dirState(t)["move"] != nil })
	for _, patch := range []map[string]any{{"walMove": map[string]any{"enabled": false}}, {"enabled": false}} {
		if st, body := m.leader.Do("PATCH", "/warmup/settings", patch, nil); st != 200 {
			t.Fatalf("switching off %v: %d %v", patch, st, body)
		}
	}
	if body := m.settle(t, id, 15*time.Minute); body["state"] != "done" {
		t.Fatalf("the move ended %v after the switches went off: %v\n%s", body["state"], body["error"], m.walLog())
	}
	m.allMoved(t)
	m.healthy(t)
	if st, body := m.leader.Do("POST", "/servers/"+m.old.Host+"/wal-directory/move", map[string]any{"directory": wmRoot, "acknowledgeDowntime": true}, nil); st != 409 || body["code"] != "warmup_disabled" {
		t.Errorf("a new move while Warm-up is off: %d %v", st, body)
	}
	m.finish(t)
}
