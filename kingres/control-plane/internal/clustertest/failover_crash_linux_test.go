// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
)

// A primary whose postmaster is killed (SIGKILL, the out-of-memory killer) while its kingresd goes on renewing the lease: the benchmark of phase 17 found that
// nothing started it again and no failover came, because the automatic failover judges servers whose heartbeats stopped, and this server was alive (finding F-1).
// The supervisor of the primaries (internal/supervise) starts the instance again; while it is down the manager leader says so (overview and alert).

// postmasterOf is the process id in the lock file of the instance of a node, and whether that process is alive.
func postmasterOf(n *clustertest.Node, dir int) (pid int, alive bool) {
	b, err := os.ReadFile(filepath.Join(n.DataDir, "instances", strconv.Itoa(dir), "pgdata", "postmaster.pid"))
	if err != nil {
		return 0, false
	}
	pid, err = strconv.Atoi(strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0]))
	if err != nil || pid <= 1 {
		return 0, false
	}
	// A zombie is not alive: the test process is not its parent, but a reaper that is missing would leave one.
	if st, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		s := string(st)
		if i := strings.LastIndex(s, ")"); i >= 0 && i+2 < len(s) && s[i+2] == 'Z' {
			return pid, false
		}
	}
	return pid, syscall.Kill(pid, 0) == nil
}

// killPostmaster sends SIGKILL to the postmaster of the primary instance of the node (its directory 1: the home instance of a server is the primary of the
// group of that server until a failover moves it) and returns the process id.
func killPostmaster(t *testing.T, n *clustertest.Node) int {
	t.Helper()
	pid, alive := postmasterOf(n, 1)
	if !alive {
		t.Fatalf("the instance of node %d does not run", n.Index)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("killing the postmaster %d: %v", pid, err)
	}
	return pid
}

// untilRestarted waits until the instance runs under a postmaster other than the killed one and returns how long that took.
func untilRestarted(t *testing.T, n *clustertest.Node, killed int, from time.Time, bound time.Duration) time.Duration {
	t.Helper()
	until(t, bound, "the postmaster of node "+strconv.Itoa(n.Index)+" to run again", func() bool {
		pid, alive := postmasterOf(n, 1)
		return alive && pid != killed
	})
	return time.Since(from)
}

func clusterHealth(t *testing.T, n *clustertest.Node) (health string, unavailable float64) {
	t.Helper()
	st, body := n.Do("GET", "/cluster", nil, nil)
	if st != 200 {
		return "", 0
	}
	h, _ := body["health"].(string)
	b, _ := body["buckets"].(map[string]any)
	u, _ := b["unavailable"].(float64)
	return h, u
}

// The postmaster of the primary of a group is killed with SIGKILL. With automatic failover on (30 s) the instance is started again by kingresd well before
// the failover timeout, no failover is made, the writers go on, every acknowledged row is there and the overview says healthy again.
func TestAKilledPrimaryPostmasterIsStartedAgainBeforeTheFailoverTimeout(t *testing.T) {
	c, port, pool := foCluster(t)
	leader := c.Leader()
	g, old, _ := foVictim(t, c)
	autoEnable(t, leader, 100)
	waitFacts(t, leader, g)
	var survivors []*clustertest.Node
	for _, n := range c.Nodes {
		if n != old {
			survivors = append(survivors, n)
		}
	}
	w := startFoWriters(survivors, port, pool)
	until(t, time.Minute, "rows acknowledged before the kill", func() bool { return w.count() > 40 })
	t0 := time.Now()
	pid := killPostmaster(t, old)
	took := untilRestarted(t, old, pid, t0, 25*time.Second)
	t.Logf("the postmaster %d of group %d was killed; a new one ran %s later", pid, g, took.Round(100*time.Millisecond))
	before := w.count()
	until(t, time.Minute, "writes after the restart ("+w.lastError()+")", func() bool { return w.count() > before+30 })
	acked := w.Stop()
	for _, n := range survivors {
		have := foReadIDs(t, n, port, pool)
		for rid := range acked {
			if !have[rid] {
				t.Errorf("acknowledged row %d is missing when read through %s", rid, n.Host)
				break
			}
		}
	}
	// Longer than the failover timeout and the lease together: the restart is the whole answer, no failover follows.
	time.Sleep(45 * time.Second)
	if r := autoReports(t, leader, "automatic"); len(r) != 0 {
		t.Fatalf("a failover was made for a primary that was started again: %v", r)
	}
	if a := autoSettingsOf(t, leader); a["eventsSinceReset"] != float64(0) {
		t.Errorf("the counter of automatic failovers: %v", a)
	}
	until(t, time.Minute, "the overview to say healthy", func() bool { h, u := clusterHealth(t, leader); return h == "healthy" && u == 0 })
	waitAlert(t, leader, "unavailableBuckets", false, time.Minute)
	if !strings.Contains(old.Log(), "ended without a shutdown") {
		t.Errorf("the log of the server does not say that the postmaster crashed:\n%s", old.LogTail(3000))
	}
}

// While the killed primary is down (the restart is held back by a fault of the test) the manager leader says so: the overview is critical with the buckets of
// the group unavailable, and the alert unavailableBuckets names the group. When the hold ends the instance runs, the overview is healthy and the alert clears.
func TestWhileAKilledPrimaryIsDownTheClusterSaysSo(t *testing.T) {
	c, port, pool := foCluster(t)
	leader := c.Leader()
	g, old, _ := foVictim(t, c)
	waitFacts(t, leader, g)
	if h, _ := clusterHealth(t, leader); h != "healthy" {
		t.Fatalf("the cluster is not healthy before the kill: %s", h)
	}
	old.SetFaults(fault.Spec{FailoverPoint: "supervise:hold", FailoverMode: "pause"})
	t0 := time.Now()
	pid := killPostmaster(t, old)
	until(t, 90*time.Second, "the overview to say critical with unavailable buckets", func() bool {
		h, u := clusterHealth(t, leader)
		return h == "critical" && u > 0
	})
	waitAlert(t, leader, "unavailableBuckets", true, 90*time.Second)
	subject := ""
	_, body := leader.Do("GET", "/alerts?limit=200", nil, nil)
	for _, it := range items(t, body) {
		if it["kind"] == "unavailableBuckets" && it["state"] != "resolved" {
			s, _ := it["subject"].(map[string]any)
			if sg, ok := s["shardGroupId"].(float64); ok && int(sg) == g {
				subject = "group"
			}
			if it["severity"] != "critical" {
				t.Errorf("the alert is not critical: %v", it)
			}
		}
	}
	if subject == "" {
		t.Errorf("no open alert names the group %d: %v", g, body)
	}
	if _, alive := postmasterOf(old, 1); alive {
		t.Fatal("the instance runs although its restart is held back")
	}
	t.Logf("down for %s: the overview and the alert say so", time.Since(t0).Round(time.Second))
	old.Heal()
	untilRestarted(t, old, pid, t0, 60*time.Second)
	until(t, 90*time.Second, "the overview to say healthy again", func() bool { h, u := clusterHealth(t, leader); return h == "healthy" && u == 0 })
	waitAlert(t, leader, "unavailableBuckets", false, 90*time.Second)
	// The group takes writes again.
	w := startFoWriters([]*clustertest.Node{leader}, port, pool)
	until(t, time.Minute, "writes after the restart ("+w.lastError()+")", func() bool { return w.count() > 20 })
	w.Stop()
}

// A primary that is killed again soon after the supervisor started it is a crash loop: the second start waits (5 seconds) and the log says so, the
// instance runs again after that, and the cluster is healthy once more.
func TestAPrimaryKilledTwiceInARowIsStartedAgainWithAPause(t *testing.T) {
	c, _, _ := foCluster(t)
	leader := c.Leader()
	g, old, _ := foVictim(t, c)
	waitFacts(t, leader, g)
	pid1 := killPostmaster(t, old)
	untilRestarted(t, old, pid1, time.Now(), 40*time.Second)
	// The start has ended (the log says so; a postmaster whose lock file exists may still be in recovery, and a kill then fails the start of the supervisor, which is not a loop).
	until(t, 60*time.Second, "the supervisor to report the start", func() bool { return strings.Contains(old.Log(), "runs again") })
	t1 := time.Now()
	pid2 := killPostmaster(t, old)
	took := untilRestarted(t, old, pid2, t1, 60*time.Second)
	t.Logf("the second kill was followed by a start %s later", took.Round(100*time.Millisecond))
	if took < 4*time.Second {
		t.Errorf("the instance of a crash loop was started again after %s: no pause", took)
	}
	if !strings.Contains(old.Log(), "a crash loop") {
		t.Errorf("the log does not tell the crash loop:\n%s", old.LogTail(3000))
	}
	until(t, 90*time.Second, "the overview to say healthy again", func() bool { h, u := clusterHealth(t, leader); return h == "healthy" && u == 0 })
}
