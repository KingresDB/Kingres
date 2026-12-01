// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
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

// On a cluster of three servers of its own (the shared cluster has had failovers, so the host of the map group is not the one that a test can name beforehand):
// the first restart on the host of the primary of the map group, in a removal (primaries first), keeps that instance down for a time.
//
// Shorter than the group lease: the lease of the group does not lapse, and the change is done on every server, with nothing rolled back.
//
// Longer than the group lease: the primary loses its lease by design (a primary that is down for longer than its lease is fenced, and the start gate refuses a
// fenced primary until the lease manager holds the lease again), so the restart of the step is refused. What the code guarantees is a safe end, not that the
// change goes through: the task is done or has failed with a message that names the instance (and the list was rolled back on every server), the recorded list
// is the one that every server runs, and no instance is left down, because the lease manager starts the primary again.
func TestPreloadRestartOfTheMapGroupPrimaryWithASlowStop(t *testing.T) {
	hook := os.Getenv("KINGRES_TEST_PRELOAD_LIBRARY") != ""
	if !hook && os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("no test hook library and no files of the bundled extensions")
	}
	lib := extraLibrary()
	if lib == "" {
		t.Skip("no library outside the fixed head of the preload list")
	}
	groupLease := config.DefaultHA().LeaseDuration // the harness starts kingresd with its defaults
	for _, tc := range []struct {
		name string
		stop time.Duration
		done bool // the change must go through
	}{
		{"shorter than the group lease", groupLease / 3, true},
		{"longer than the group lease", 3 * groupLease, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := clustertest.Form(t, 3)
			leader := c.Leader()
			waitStandbys(t, c, 1) // a change of the preload list is refused (409) while a standby is being copied
			nodes := readNodes(t, leader)
			var mapHost *clustertest.Node
			for _, nd := range nodes {
				if nd.group == 0 && nd.primary {
					for _, cn := range c.Nodes {
						if cn.Host == nd.host {
							mapHost = cn
						}
					}
				}
			}
			if mapHost == nil {
				t.Fatalf("no server for the primary of the map group: %+v", nodes)
			}
			// The list is in place first (a change without a fault), then it is removed with the fault on the host of the map group.
			if task := putPreload(t, leader, []string{lib}, true); task["state"] != "done" {
				t.Fatalf("adding: %v %v\n%s", task["state"], task["error"], leader.LogTail(3000))
			}
			readNodes(t, leader)
			for _, cn := range c.Nodes {
				s := fault.Spec{}
				if cn == mapHost {
					s.PreloadRestartSlowStop = int(tc.stop / time.Second)
				}
				cn.SetFaults(s)
			}
			task := putPreload(t, leader, nil, true)
			for _, cn := range c.Nodes {
				cn.SetFaults(fault.Spec{})
			}
			t.Logf("END STATE of the task after a stop of %v: %v, error %v", tc.stop, task["state"], task["error"])
			if tc.done {
				if task["state"] != "done" {
					t.Fatalf("a stop shorter than the group lease: the task ended %v %v\n%s", task["state"], task["error"], leader.LogTail(3000))
				}
			} else {
				e, _ := task["error"].(map[string]any)
				switch task["state"] {
				case "done":
					// The lease manager was quick enough: also a safe end.
				case "failed":
					if e == nil || !strings.Contains(fmt.Sprint(e["message"]), "instance ") {
						t.Fatalf("the task failed without a message that names the instance: %v", task["error"])
					}
				default:
					t.Fatalf("the task ended %v %v", task["state"], task["error"])
				}
			}
			// Whatever the task did: no instance is left down, and what is recorded is what every server runs.
			until(t, 5*time.Minute, "every server to run its instances again", func() bool {
				for _, cn := range c.Nodes {
					if !instanceListens(cn) {
						return false
					}
				}
				return true
			})
			readNodes(t, leader) // the standbys are back too
			until(t, 3*time.Minute, "the recorded list and the running list to agree on every server", func() bool {
				extra, servers := preloadLists(t, leader)
				if len(servers) != 3 {
					return false
				}
				for _, s := range servers {
					if s["pendingRestart"] != false || s["differs"] != false {
						return false
					}
					if strings.HasSuffix(strs(s["running"]), ","+lib) != (len(extra) == 1) {
						return false
					}
				}
				return len(extra) <= 1
			})
		})
	}
}
