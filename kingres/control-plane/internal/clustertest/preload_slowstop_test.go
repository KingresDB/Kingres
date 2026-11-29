// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
)

// A preload change on a one-server install restarts the instance that holds the system database, and the lease of the task is a row of that database: a stop
// with a long shutdown checkpoint (the fault keeps the instance down for that long) used to lose the lease, and the instance was left stopped.

func slowStopCluster(t *testing.T) (*clustertest.Node, string) {
	t.Helper()
	if os.Getenv("KINGRES_TEST_PRELOAD_LIBRARY") == "" && os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("no test hook library and no files of the bundled extensions")
	}
	lib := extraLibrary()
	if lib == "" {
		t.Skip("no library outside the fixed head of the preload list")
	}
	c := clustertest.New(t, 1)
	n := c.Leader()
	n.Extra = []string{"-internal-listen="}
	n.Start()
	n.InitCluster("slow-stop")
	return n, lib
}

func sharedLibs(t *testing.T, n *clustertest.Node) string {
	t.Helper()
	db := n.ServicePG("postgres")
	defer func() { _ = db.Close(context.Background()) }()
	var s string
	if err := db.QueryRow(context.Background(), "SHOW shared_preload_libraries").Scan(&s); err != nil {
		t.Fatalf("shared_preload_libraries: %v", err)
	}
	return strings.ReplaceAll(s, " ", "")
}

// The stop outlasts the lease that the task would have without the extension (20 s trusted of 30): the step lengthens its lease first, so the change is done.
func TestPreloadRestartWithASlowStopOnAOneServerInstallKeepsTheLease(t *testing.T) {
	n, lib := slowStopCluster(t)
	n.SetFaults(fault.Spec{PreloadRestartSlowStop: 25})
	task := putPreload(t, n, []string{lib}, true)
	if task["state"] != "done" {
		t.Fatalf("adding with a slow stop: %v %v\n%s", task["state"], task["error"], n.LogTail(4000))
	}
	if strings.Contains(n.Log(), "task lease not confirmed in time") {
		t.Fatalf("the lease was lost although the step lengthened it\n%s", n.LogTail(3000))
	}
	if got := sharedLibs(t, n); !strings.HasSuffix(got, ","+lib) {
		t.Fatalf("shared_preload_libraries = %q", got)
	}
	// And back, with a normal stop.
	if task = putPreload(t, n, nil, true); task["state"] != "done" {
		t.Fatalf("removing: %v %v", task["state"], task["error"])
	}
}

// The stop outlasts even the lengthened lease (the cover is 5 s here): the run loses the lease, but the instance is started again, nothing is rolled back by
// the run that lost it, the next holder of the task runs the step again and the task ends done; a new request works.
func TestPreloadRestartThatLosesTheLeaseLeavesNoStoppedInstance(t *testing.T) {
	n, lib := slowStopCluster(t)
	n.SetFaults(fault.Spec{PreloadRestartSlowStop: 45, PreloadRestartCoverSeconds: 5})
	body := n.Expect(202, "PUT", "/cluster/preload", map[string]any{"libraries": []string{lib}, "restart": true, "acknowledgeDowntime": true})
	task := n.WaitTask(clustertest.TaskID(body), 10*time.Minute)
	if !strings.Contains(n.Log(), "task lease not confirmed in time") {
		t.Fatalf("the lease was not lost: the test does not test what it says\n%s", n.LogTail(3000))
	}
	// The instance runs again, whatever the task says.
	until(t, 3*time.Minute, "the instance to accept connections", func() bool {
		db, err := n.PG(context.Background(), "kingresd", servicePassword(t, n), "postgres")
		if err != nil {
			return false
		}
		_ = db.Close(context.Background())
		return true
	})
	if task["state"] != "done" {
		t.Fatalf("the task ended %v: %v\n%s", task["state"], task["error"], n.LogTail(4000))
	}
	if got := sharedLibs(t, n); !strings.HasSuffix(got, ","+lib) {
		t.Fatalf("shared_preload_libraries = %q", got)
	}
	extra, servers := preloadLists(t, n)
	if strings.Join(extra, ",") != lib {
		t.Fatalf("the record: %v", extra)
	}
	if s := servers[n.Host]; s["differs"] != false || s["pendingRestart"] != false {
		t.Fatalf("server state %+v", s)
	}
	// A new request works.
	if task = putPreload(t, n, nil, true); task["state"] != "done" {
		t.Fatalf("removing after it: %v %v", task["state"], task["error"])
	}
}

// On a cluster of three servers: the restart of the primary of the map group, which holds the system database and with it the lease of the task, takes a
// stop that outlasts the lease (and, in the second case, the extension too). The change ends done, every server runs the list, and no instance is left down.
func TestPreloadRestartOfTheMapGroupPrimaryWithASlowStop(t *testing.T) {
	hook := os.Getenv("KINGRES_TEST_PRELOAD_LIBRARY") != ""
	if !hook && os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("no test hook library and no files of the bundled extensions")
	}
	lib := extraLibrary()
	if lib == "" {
		t.Skip("no library outside the fixed head of the preload list")
	}
	c := sharedCluster(t)
	leader := c.Nodes[0]
	nodes := readNodes(t, leader)
	var mapHost *clustertest.Node
	for _, n := range nodes {
		if n.group == 0 && n.primary {
			for _, cn := range c.Nodes {
				if cn.Host == n.host {
					mapHost = cn
				}
			}
		}
	}
	if mapHost == nil {
		t.Fatalf("no server for the primary of the map group: %+v", nodes)
	}
	const lost = "task lease not confirmed in time"
	// The task runs on the leader of the manager, which need not be the first node: the cover is set on every node and the lease loss is counted in every log.
	lostCount := func() int {
		n := 0
		for _, cn := range c.Nodes {
			n += strings.Count(cn.Log(), lost)
		}
		return n
	}
	for _, tc := range []struct {
		name     string
		stop     int  // seconds that the instance of the map group is kept down (on its server)
		cover    int  // seconds of the lease extension (on the node that runs the task); 0 is the production value
		wantLost bool // the lease must have been lost
	}{
		{"extended", 25, 0, false},
		{"lost", 45, 5, true},
	} {
		for _, cn := range c.Nodes {
			s := fault.Spec{PreloadRestartCoverSeconds: tc.cover}
			if cn == mapHost {
				s.PreloadRestartSlowStop = tc.stop
			}
			cn.SetFaults(s)
		}
		lostBefore := lostCount()
		task := putPreload(t, leader, []string{lib}, true)
		for _, cn := range c.Nodes {
			cn.SetFaults(fault.Spec{})
		}
		if got := lostCount() > lostBefore; got != tc.wantLost {
			t.Fatalf("%s: the lease was lost: %v, want %v\n%s", tc.name, got, tc.wantLost, leader.LogTail(3000))
		}
		if task["state"] != "done" {
			t.Fatalf("%s: adding: %v %v\n%s", tc.name, task["state"], task["error"], leader.LogTail(3000))
		}
		extra, servers := preloadLists(t, leader)
		if strings.Join(extra, ",") != lib || len(servers) != 3 {
			t.Fatalf("%s: extra %v, %d servers", tc.name, extra, len(servers))
		}
		for id, s := range servers {
			if s["pendingRestart"] != false || s["differs"] != false || !strings.HasSuffix(strs(s["running"]), ","+lib) {
				t.Fatalf("%s: server %s %+v", tc.name, id, s)
			}
		}
		if task = putPreload(t, leader, nil, true); task["state"] != "done" {
			t.Fatalf("%s: removing: %v %v\n%s", tc.name, task["state"], task["error"], leader.LogTail(3000))
		}
		readNodes(t, leader)
	}
}
