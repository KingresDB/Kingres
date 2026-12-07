// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// 0.3.1 defect: the lease watchdog of a primary ends when its instance stops, and was started again only by the next lease round (or never
// again for an instance that a planned restart brought back). A switchover or failover asked right after a planned restart was refused with
// 409 cluster_inconsistent ("No watchdog runs"). The watchdog must run again as soon as the restarted primary accepts connections.

// watchdogOf says whether a lease watchdog of the instance of the node runs.
func watchdogOf(n *clustertest.Node, instance int) bool {
	data := filepath.Join(n.DataDir, "instances", strconv.Itoa(instance), "pgdata")
	out, _ := exec.Command("pgrep", "-f", "kingres-watchdog.*"+data).Output()
	return strings.TrimSpace(string(out)) != ""
}

// wdAfterRestart says how long after the restart returned the watchdog of the instance ran again (0 when it ran at once); false when it did not
// within the wait.
func wdAfterRestart(n *clustertest.Node, instance int, wait time.Duration) (time.Duration, bool) {
	start := time.Now()
	for time.Since(start) < wait {
		if watchdogOf(n, instance) {
			return time.Since(start), true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return 0, false
}

func wdWaitRunning(t *testing.T, n *clustertest.Node, instance int) {
	t.Helper()
	if _, ok := wdAfterRestart(n, instance, time.Minute); !ok {
		t.Fatalf("the watchdog of instance %d of node %d does not run\n%s", instance, n.Index, leaseDiag(n))
	}
}

// restartInstance restarts one instance of the server through its API and waits for the task.
func wdRestartInstance(t *testing.T, n *clustertest.Node, instance int) {
	t.Helper()
	st, body := n.Do("POST", "/this-server/instances/"+strconv.Itoa(instance)+"/restart", nil, nil)
	if st != 202 {
		t.Fatalf("restart of instance %d on node %d: %d %v", instance, n.Index, st, body)
	}
	if done := n.WaitTask(clustertest.TaskID(body), 5*time.Minute); done["state"] != "done" {
		t.Fatalf("restart task: %v %v", done["state"], done["error"])
	}
}

// wdSwitchover hands the group over and fails the test when the request is refused or the task does not end done.
func wdSwitchover(t *testing.T, e swEnv) {
	t.Helper()
	var id any
	until(t, 2*time.Minute, "the switchover to be accepted", func() bool {
		st, resp := e.leader.DoThroughRestart("POST", "/servers/"+e.old.Host+"/failover", map[string]any{"mode": "graceful", "shardGroupIds": []int{e.g},
			"targets": []map[string]any{{"shardGroupId": e.g, "serverId": e.nw.Host}}}, nil)
		if st == 202 {
			id = clustertest.TaskID(resp)
			return true
		}
		if code, _ := resp["code"].(string); st == 409 && code == "group_degraded" {
			return false // the standby has not reconnected to the restarted primary yet: not what is tested
		}
		t.Fatalf("switchover request: %d %v (the 409 cluster_inconsistent is the defect)", st, resp)
		return true
	})
	swWait(t, e, id, 8*time.Minute)
	if host := swPrimaryHost(t, e.leader, e.g); host != e.nw.Host {
		t.Fatalf("the primary of group %d is on %s, want %s", e.g, host, e.nw.Host)
	}
}

// A plain restart of a primary instance: the watchdog runs again the moment the restart is done (it was started by no round before the
// next one, two seconds later, and not at all for a restart that no round followed), and the switchover asked at once succeeds.
func TestSwitchoverRightAfterAPlainRestartOfThePrimary(t *testing.T) {
	e := wdCluster(t)
	e.w.Stop()
	// A fresh cluster: the primary of the server's own group is its first local instance (directory 1); the API names an instance by its catalog id.
	_, ids := primaryOf(t, e.leader)
	apiID := ids[e.g]
	const inst = 1
	wdWaitRunning(t, e.old, inst)
	wdEndWatchdog(t, e.old, inst)
	wdRestartInstance(t, e.old, apiID)
	if d, ok := wdAfterRestart(e.old, inst, time.Second); !ok {
		t.Fatalf("no watchdog runs for the restarted primary (instance %d of node %d) one second after the restart ended", inst, e.old.Index)
	} else {
		t.Logf("the watchdog ran again %v after the restart ended", d)
	}
	waitFacts(t, e.leader, e.g) // the standby streams again after the restart (a refusal for a degraded group is not what is tested)
	wdSwitchover(t, e)
}

// The same after config.restart: a setting that waits for a restart is applied to the server of the primary, the pending restart is run, and
// the switchover follows at once.
func TestSwitchoverRightAfterConfigRestartOfThePrimary(t *testing.T) {
	e := wdCluster(t)
	e.w.Stop()
	const inst = 1 // the primary of the server's own group is its first local instance of a fresh cluster
	wdWaitRunning(t, e.old, inst)
	wdEndWatchdog(t, e.old, inst)
	cfgApplyDone(t, e.leader, cfgChange("shared_buffers", "server", e.old.Host, "320MB"))
	until(t, time.Minute, "the setting to be pending", func() bool {
		return cfgServer(t, cfgParam(t, e.leader, "shared_buffers"), e.old.Host)["state"] == "pendingRestart"
	})
	body := e.leader.Expect(202, "POST", "/config/restarts", map[string]any{"acknowledgeDowntime": true, "serverIds": []string{e.old.Host}})
	if done := e.leader.WaitTask(clustertest.TaskID(body), 8*time.Minute); done["state"] != "done" {
		t.Fatalf("restart task: %v %v", done["state"], done["error"])
	}
	if d, ok := wdAfterRestart(e.old, inst, time.Second); !ok {
		t.Fatalf("no watchdog runs for the restarted primary (instance %d of node %d) one second after config.restart ended", inst, e.old.Index)
	} else {
		t.Logf("the watchdog ran again %v after config.restart ended", d)
	}
	waitFacts(t, e.leader, e.g) // the standby streams again after the restart (a refusal for a degraded group is not what is tested)
	wdSwitchover(t, e)
}

// A primary that was restarted is still fenced when its kingresd stops renewing: the watchdog that the restart brought back stops the
// instance once the lease has run out, with a marker, and the instance starts again only with a new lease.
func TestWatchdogAfterARestartStillFencesALostLease(t *testing.T) {
	c, groups := leaseCluster(t, true)
	victim, other := c.Nodes[1], c.Nodes[2]
	waitWatchdog(t, victim)
	wdEndWatchdog(t, victim, 1)
	_, ids := primaryOf(t, c.Leader())
	apiID, ok := ids[int(groups[1])]
	if !ok {
		apiID = victim.Index + 1 // the catalog id of the node: its first instance
	}
	wdRestartInstance(t, victim, apiID)
	if _, ok := wdAfterRestart(victim, 1, time.Second); !ok {
		t.Fatalf("no watchdog runs for the restarted primary one second after the restart ended\n%s", leaseDiag(victim))
	}
	victim.Pause()
	resumed := false
	defer func() {
		if !resumed {
			victim.Resume()
		}
	}()
	freeAfter(t, other, []*clustertest.Node{c.Nodes[0], other}, groups[1], time.Minute)
	waitInstance(t, victim, false, 30*time.Second) // stopped by the watchdog of the restarted instance while kingresd is frozen
	victim.Resume()
	resumed = true
	waitInstance(t, victim, true, 2*time.Minute)
	waitLease(t, other, victim, groups[1], "held", time.Minute)
	waitWatchdog(t, victim)
}

// wdPIDs is the process ids of the watchdogs of the instance (diagnostic).
func wdPIDs(n *clustertest.Node, instance int) string {
	data := filepath.Join(n.DataDir, "instances", strconv.Itoa(instance), "pgdata")
	out, _ := exec.Command("pgrep", "-f", "kingres-watchdog.*"+data).Output()
	return strings.Join(strings.Fields(string(out)), ",")
}

// wdCluster is swCluster with a lease round every 8 seconds: a watchdog that is missing is not put back by a round within the second the tests
// give it, so that only the start of the instance can do it.
func wdCluster(t *testing.T) swEnv {
	t.Helper()
	c, port, pool := foClusterWith(t, "-lease-duration", "20s", "-lease-renew", "8s", "-lease-margin", "3s")
	leader := c.Leader()
	g, old, nw := foVictim(t, c)
	waitFacts(t, leader, g)
	w := startFoWriters(c.Nodes, port, pool)
	until(t, time.Minute, "rows acknowledged before the test", func() bool { return w.count() > 20 })
	return swEnv{c, port, pool, leader, g, old, nw, w}
}

// wdEndWatchdog ends the watchdog of the instance, as the end of its instance does, and waits until it is gone.
func wdEndWatchdog(t *testing.T, n *clustertest.Node, instance int) {
	t.Helper()
	for _, pid := range strings.Fields(wdPIDs(n, instance)) {
		_ = exec.Command("kill", pid).Run() // the watchdog this test's own cluster started
	}
	until(t, 10*time.Second, "the watchdog to end", func() bool { return !watchdogOf(n, instance) })
}
