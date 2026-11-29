// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"context"
	"os"
	"path/filepath"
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
