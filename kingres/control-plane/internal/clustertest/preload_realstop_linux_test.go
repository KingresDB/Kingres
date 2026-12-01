// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"context"
	"fmt"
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

// A shutdown that is slow for real: the checkpointer of the instance is stopped (SIGSTOP) before the restart, so the shutdown checkpoint cannot run and
// `pg_ctl stop` gives up at its timeout (two seconds here, by the fault InstanceStopTimeoutSeconds) while the postmaster goes on stopping. The checkpointer is
// continued some seconds later and the shutdown ends.

func checkpointerPID(t *testing.T, n *clustertest.Node) int {
	t.Helper()
	db := n.ServicePG("postgres")
	defer func() { _ = db.Close(context.Background()) }()
	var pid int
	if err := db.QueryRow(context.Background(), `SELECT pid FROM pg_stat_activity WHERE backend_type = 'checkpointer'`).Scan(&pid); err != nil {
		t.Fatalf("the checkpointer of the instance: %v", err)
	}
	return pid
}

// stoppingNow says that the postmaster of the one instance of the node has begun to shut down.
func stoppingNow(n *clustertest.Node) bool {
	b, err := os.ReadFile(filepath.Join(n.DataDir, "instances", "1", "pgdata", "postmaster.pid"))
	if err != nil {
		return false
	}
	lines := strings.Split(string(b), "\n")
	return len(lines) >= 8 && strings.TrimSpace(lines[7]) == "stopping"
}

func freezeCheckpointer(t *testing.T, n *clustertest.Node) (thaw func()) {
	t.Helper()
	pid := checkpointerPID(t, n)
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatalf("stopping the checkpointer: %v", err)
	}
	thaw = func() { _ = syscall.Kill(pid, syscall.SIGCONT) }
	t.Cleanup(thaw)
	return thaw
}

// The stop takes much longer than pg_ctl waits, and the lease of the task is lengthened: the instance is started when its shutdown has ended, the restart counts
// as done, and the change is not rolled back.
func TestPreloadRestartWithARealSlowStopIsNotRolledBack(t *testing.T) {
	n, lib := slowStopCluster(t)
	n.SetFaults(fault.Spec{InstanceStopTimeoutSeconds: 2})
	thaw := freezeCheckpointer(t, n)
	body := n.Expect(202, "PUT", "/cluster/preload", map[string]any{"libraries": []string{lib}, "restart": true, "acknowledgeDowntime": true})
	until(t, time.Minute, "the instance to begin its shutdown", func() bool { return stoppingNow(n) })
	time.Sleep(8 * time.Second) // beyond the two seconds of pg_ctl
	thaw()
	task := n.WaitTask(clustertest.TaskID(body), 10*time.Minute)
	if task["state"] != "done" {
		t.Fatalf("the task ended %v: %v\n%s", task["state"], task["error"], n.LogTail(4000))
	}
	if !strings.Contains(n.Log(), "the stop took longer than the stop timeout") {
		t.Fatalf("the stop did not outlast pg_ctl: the test does not test what it says\n%s", n.LogTail(3000))
	}
	if got := sharedLibs(t, n); !strings.HasSuffix(got, ","+lib) {
		t.Fatalf("shared_preload_libraries = %q", got)
	}
	extra, servers := preloadLists(t, n)
	if strings.Join(extra, ",") != lib || servers[n.Host]["differs"] != false || servers[n.Host]["pendingRestart"] != false {
		t.Fatalf("the record %v, the server %+v", extra, servers[n.Host])
	}
}

// kingresd is asked to stop while the restart waits for the shutdown: the instance is not started behind its back (a primary that runs after the watchdog
// stood down and the service went away has nobody to renew its lease), and the next start of the service brings it back.
func TestRestartWaitingForAShutdownDoesNotStartTheInstanceWhenTheServiceStops(t *testing.T) {
	n, lib := slowStopCluster(t)
	n.SetFaults(fault.Spec{InstanceStopTimeoutSeconds: 2})
	thaw := freezeCheckpointer(t, n)
	n.Expect(202, "PUT", "/cluster/preload", map[string]any{"libraries": []string{lib}, "restart": true, "acknowledgeDowntime": true})
	until(t, time.Minute, "the instance to begin its shutdown", func() bool { return stoppingNow(n) })
	time.Sleep(4 * time.Second)
	time.AfterFunc(4*time.Second, thaw) // the shutdown ends while the orderly stop of the service waits for it
	// The orderly stop of the service (ExecStop of the unit) is the process "kingresd -stop-instances"; the kingresd that runs the restart does not know it except by the stand-down mark.
	if out, err := n.StopInstances(); err != nil {
		t.Fatalf("stopping the instances: %v\n%s", err, out)
	}
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if instanceListens(n) {
			t.Fatalf("the instance runs although the service was asked to stop during the restart\n%s", n.LogTail(3000))
		}
		time.Sleep(500 * time.Millisecond)
	}
	// The service goes away and comes back: the next start starts the instance.
	n.Stop()
	n.SetFaults(fault.Spec{})
	n.Start()
	waitLogin(t, n)
	until(t, 2*time.Minute, "the instance to run after the service started", func() bool { return instanceListens(n) })
}

// runningInstances lists the postmasters of the instances of the node that are alive, from their own pid files (<data dir>/instances/*/pgdata/postmaster.pid), so that
// another cluster of the same run, whose standbys listen in the same range of ports, cannot be taken for an instance of this node.
func runningInstances(n *clustertest.Node) []int {
	files, _ := filepath.Glob(filepath.Join(n.DataDir, "instances", "*", "pgdata", "postmaster.pid"))
	var pids []int
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0]))
		if err == nil && pid > 0 && syscall.Kill(pid, 0) == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

// The store is on another server than the restarted instance, so the task keeps its lease and can act when the restart of an instance of server B is refused
// because the service of B is being stopped: the instance on B stays down, the task is not rolled back (a rollback would start instances), and when the
// service of B has started again the task goes on and finishes with the new list on every server.
func TestPreloadRestartOnAServerWhoseServiceStopsKeepsItsInstancesDownAndDoesNotRollBack(t *testing.T) {
	hook := os.Getenv("KINGRES_TEST_PRELOAD_LIBRARY") != ""
	if !hook && os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("no test hook library and no files of the bundled extensions")
	}
	lib := extraLibrary()
	if lib == "" {
		t.Skip("no library outside the fixed head of the preload list")
	}
	c := clustertest.Form(t, 3)
	leader := c.Leader()
	waitStandbys(t, c, 1) // a change of the preload list is refused (409) while a standby is being copied
	nodes := readNodes(t, leader)
	var mapHost, b *clustertest.Node
	for _, nd := range nodes {
		if nd.group == 0 && nd.primary {
			for _, cn := range c.Nodes {
				if cn.Host == nd.host {
					mapHost = cn
				}
			}
		}
	}
	for _, cn := range c.Nodes {
		if cn != leader && cn != mapHost {
			b = cn
		}
	}
	if mapHost == nil || b == nil {
		t.Fatalf("no server that is neither the leader nor the host of the store: %+v", nodes)
	}
	// The first restart on B keeps its instance down for 40 s (the instance is stopped, as for a slow shutdown); the orderly stop of the service of B comes meanwhile.
	b.SetFaults(fault.Spec{PreloadRestartSlowStop: 40})
	body := leader.Expect(202, "PUT", "/cluster/preload", map[string]any{"libraries": []string{lib}, "restart": true, "acknowledgeDowntime": true})
	id := clustertest.TaskID(body)
	until(t, 3*time.Minute, "the restart of an instance of server B to begin", func() bool {
		st, tk := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
		if st != 200 {
			return false
		}
		prog, _ := tk["progress"].(map[string]any)
		for _, s := range anyList(prog["steps"]) {
			m := s.(map[string]any)
			if strings.HasSuffix(m["name"].(string), "on server "+b.Host) && strings.HasPrefix(m["name"].(string), "Restart") && m["state"] == "running" {
				return true
			}
		}
		return false
	})
	time.Sleep(3 * time.Second)
	if out, err := b.StopInstances(); err != nil {
		t.Fatalf("stopping the instances of B: %v\n%s", err, out)
	}
	// Beyond the pause of the fault: the restart was refused, and nothing that runs in the kingresd of B (the restart, the standby agent, the lease manager) starts an
	// instance behind the stop of the service; the task is not rolled back.
	time.Sleep(45 * time.Second)
	if !strings.Contains(b.Log()+leader.Log(), "the service is stopping") {
		t.Fatalf("the restart of the instance of B was not refused for the stop of the service\n%s", b.LogTail(3000))
	}
	if pids := runningInstances(b); len(pids) > 0 {
		t.Fatalf("an instance of server B runs (postmasters %v) although its service was stopped during the restart\n%s", pids, b.LogTail(3000))
	}
	st, tk := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
	if st != 200 || tk["state"] == "failed" || tk["state"] == "done" {
		t.Fatalf("the task is %v %v: it must wait for server B, not fail or finish\n%s", st, tk["state"], leader.LogTail(3000))
	}
	// The service of B goes away and comes back: its instances start, the task goes on.
	b.Stop()
	b.SetFaults(fault.Spec{})
	b.Start()
	waitLogin(t, b)
	task := leader.WaitTask(id, 10*time.Minute)
	if task["state"] != "done" {
		t.Fatalf("the task ended %v: %v\n%s", task["state"], task["error"], leader.LogTail(4000))
	}
	extra, servers := preloadLists(t, leader)
	if strings.Join(extra, ",") != lib || len(servers) != 3 {
		t.Fatalf("extra %v, %d servers", extra, len(servers))
	}
	for sid, s := range servers {
		if s["pendingRestart"] != false || s["differs"] != false || !strings.HasSuffix(strs(s["running"]), ","+lib) {
			t.Fatalf("server %s %+v", sid, s)
		}
	}
}
