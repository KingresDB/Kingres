// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// Phase 15, the preload allowlist on a cluster of three servers with a standby for every group (design extension-management-phase15.md, "Preload
// allowlist"): the order of the restarts when a library is added and when it is removed, and the rollback to the previous list when a restart is cut short.

type clusterNode struct {
	id, group int
	host      string
	primary   bool
}

// readNodes reads the instances of the cluster from the catalog of the sharding extension.
func readNodes(t *testing.T, leader *clustertest.Node) map[int]clusterNode {
	t.Helper()
	var out map[int]clusterNode
	db := leader.ServicePG("kingres_system") // one connection for the whole wait: a loop of new ones would use up max_connections
	defer func() { _ = db.Close(context.Background()) }()
	until(t, 4*time.Minute, "a ready standby for every group and the catalog of the instances", func() bool {
		out = map[int]clusterNode{}
		ready := 0
		if rows, err := db.Query(context.Background(), `SELECT count(*) FROM kingres_cp.standby WHERE state = 'ready'`); err == nil {
			for rows.Next() {
				_ = rows.Scan(&ready)
			}
			rows.Close()
		}
		if ready < 3 {
			return false
		}
		rows, err := db.Query(context.Background(), `SELECT node_id, group_id, host, role FROM kingres.node WHERE is_active ORDER BY node_id`)
		if err != nil {
			return false
		}
		defer rows.Close()
		for rows.Next() {
			var n clusterNode
			var role string
			if err := rows.Scan(&n.id, &n.group, &n.host, &role); err != nil {
				return false
			}
			n.primary = role == "primary"
			out[n.id] = n
		}
		return len(out) >= 6
	})
	return out
}

var restartStepRE = regexp.MustCompile(`^Restart instance (\d+) \((primary|standby)\) on server (\S+)$`)

type restartStep struct {
	instance int
	role     string
	server   string
	state    string
}

func restartSteps(task map[string]any) []restartStep {
	var out []restartStep
	prog, _ := task["progress"].(map[string]any)
	for _, s := range anyList(prog["steps"]) {
		m := s.(map[string]any)
		if g := restartStepRE.FindStringSubmatch(m["name"].(string)); g != nil {
			id, _ := strconv.Atoi(g[1])
			out = append(out, restartStep{instance: id, role: g[2], server: g[3], state: m["state"].(string)})
		}
	}
	return out
}

// checkOrder fails unless the restarts are in the order of the design: adding, every standby before every primary; removing, every primary before every
// standby; in each of the two phases the instances of the map group (group 0) come last, and the others by group.
func checkOrder(t *testing.T, steps []restartStep, nodes map[int]clusterNode, adding bool) {
	t.Helper()
	first := "standby"
	if !adding {
		first = "primary"
	}
	if len(steps) != len(nodes) {
		t.Fatalf("%d restart steps for %d instances: %+v", len(steps), len(nodes), steps)
	}
	phase := func(role string) int {
		if role == first {
			return 0
		}
		return 1
	}
	for i := 1; i < len(steps); i++ {
		a, b := steps[i-1], steps[i]
		if phase(a.role) > phase(b.role) {
			t.Fatalf("a %s is restarted before a %s: %+v", b.role, a.role, steps)
		}
		if phase(a.role) == phase(b.role) {
			ga, gb := nodes[a.instance].group, nodes[b.instance].group
			rank := func(g int) int {
				if g == 0 {
					return 1 << 30 // the map group is last
				}
				return g
			}
			if rank(ga) > rank(gb) {
				t.Fatalf("group %d is restarted before group %d (the map group goes last): %+v", ga, gb, steps)
			}
		}
	}
	for _, s := range steps {
		if n := nodes[s.instance]; (s.role == "primary") != n.primary || s.server != n.host {
			t.Fatalf("step %+v does not match the catalog %+v", s, n)
		}
	}
	// The first of the phase of the primaries is never the map group, and the last step is the primary or the standby of the map group.
	if last := steps[len(steps)-1]; nodes[last.instance].group != 0 {
		t.Fatalf("the last restart is of group %d, not of the map group: %+v", nodes[last.instance].group, steps)
	}
}

func preloadLists(t *testing.T, leader *clustertest.Node) (extra []string, servers map[string]map[string]any) {
	t.Helper()
	body := leader.Expect(200, "GET", "/cluster/preload", nil)
	for _, l := range anyList(body["extra"]) {
		extra = append(extra, l.(string))
	}
	servers = map[string]map[string]any{}
	for _, s := range anyList(body["servers"]) {
		m := s.(map[string]any)
		servers[m["serverId"].(string)] = m
	}
	return extra, servers
}

func strs(v any) string {
	var out []string
	for _, x := range anyList(v) {
		out = append(out, x.(string))
	}
	return strings.Join(out, ",")
}

func putPreload(t *testing.T, leader *clustertest.Node, libs []string, restart bool) map[string]any {
	t.Helper()
	body := leader.Expect(202, "PUT", "/cluster/preload", map[string]any{"libraries": libs, "restart": restart, "acknowledgeDowntime": restart})
	return leader.WaitTask(clustertest.TaskID(body), 10*time.Minute)
}

func TestPreloadChangeOrderAndRollbackOnACluster(t *testing.T) {
	// The test adds a library that the registry lists and that is not in the fixed head. Since 0.1.0 the head holds pg_stat_statements, the only library
	// that the registry has, so there is nothing to add until the first extension that needs its library (pgaudit, pg_cron) is in the registry.
	hook := os.Getenv("KINGRES_TEST_PRELOAD_LIBRARY") != ""
	if !hook && os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("REAL-EXTENSION TESTS SKIPPED: no test hook library and no files of the bundled extensions (KINGRES_TEST_REAL_EXTENSIONS=1 with the files of a release build); the release gate runs this test with it, and then the library of the registry, pgaudit, is the one that the test adds")
	}
	if extraLibrary() == "" {
		t.Skip("no entry of the registry has a library outside the fixed head of the preload list and the test hook of kingresd is not set (KINGRES_TEST_PRELOAD_LIBRARY)")
	}
	c := sharedCluster(t)
	leader := c.Nodes[0]
	// The hook is in a kingresd that was built with the tag kingres_testhooks, and that kingresd says so in the overview of the cluster.
	// With the real library (pgaudit of the registry, its files of a release build in the installation) no hook is needed and the cluster is not "unsupported"; with the hook the
	// kingresd must be one that was built with the tag and says so.
	if ov := leader.Expect(200, "GET", "/cluster", nil); hook && (ov["unsupported"] != true || !strings.Contains(fmt.Sprint(ov["unsupportedReasons"]), "built for the tests")) {
		t.Skip("the kingresd of this run was not built with the tag kingres_testhooks (run-integration.ps1 does): it has no library for the preload test")
	}
	nodes := readNodes(t, leader)
	if len(c.Nodes) != 3 {
		t.Fatalf("%d servers", len(c.Nodes))
	}
	standbys := 0
	for _, n := range nodes {
		if !n.primary {
			standbys++
		}
	}
	if standbys < 3 {
		t.Fatalf("a standby for every group is needed: %+v", nodes)
	}
	before, servers := preloadLists(t, leader)
	if len(before) != 0 {
		t.Fatalf("the cluster starts with extra libraries: %v", before)
	}
	fixed := strs(servers[leader.Host]["running"])
	if !strings.HasPrefix(fixed, "kingres_shard,kingres_ledger") {
		t.Fatalf("the fixed head %q", fixed)
	}
	lib := extraLibrary()
	if hook {
		t.Logf("PRELOAD TEST RUNS with the test hook library %s", lib)
	} else {
		t.Logf("REAL-EXTENSION TESTS RUN: the preload test adds the real library %s", lib)
	}
	check := func(what, wantExtra string) {
		t.Helper()
		extra, servers := preloadLists(t, leader)
		if strings.Join(extra, ",") != wantExtra {
			t.Fatalf("%s: extra %v", what, extra)
		}
		wantList := fixed
		if wantExtra != "" {
			wantList = fixed + "," + wantExtra
		}
		if len(servers) != 3 {
			t.Fatalf("%s: %d servers", what, len(servers))
		}
		for id, s := range servers {
			if strs(s["configured"]) != wantList || strs(s["running"]) != wantList || s["pendingRestart"] != false || s["differs"] != false {
				t.Fatalf("%s: server %s %+v, want %s", what, id, s, wantList)
			}
		}
	}

	// Adding a library: standbys first, the map group last; every server ends with the list.
	task := putPreload(t, leader, []string{lib}, true)
	if task["state"] != "done" {
		t.Fatalf("adding: %v %v\n%s", task["state"], task["error"], leader.LogTail(3000))
	}
	checkOrder(t, restartSteps(task), nodes, true)
	check("after adding", lib)

	// Removing it: primaries first, the map group last.
	task = putPreload(t, leader, nil, true)
	if task["state"] != "done" {
		t.Fatalf("removing: %v %v\n%s", task["state"], task["error"], leader.LogTail(3000))
	}
	checkOrder(t, restartSteps(task), nodes, false)
	check("after removing", "")

	// A restart that is cut short: the standby of the last group before the map group goes down in the middle of its restart. The task rolls back: the
	// previous list is written on every server and put back into the record, and the instances that were restarted with the new list are restarted
	// again with the old one.
	var victim clusterNode
	for _, n := range nodes {
		if !n.primary && n.group != 0 && n.group > victim.group {
			victim = n
		}
	}
	if victim.id == 0 {
		t.Fatalf("no standby of a group other than the map group: %+v", nodes)
	}
	var host *clustertest.Node
	for _, n := range c.Nodes {
		if n.Host == victim.host {
			host = n
		}
	}
	if host == nil {
		t.Fatalf("no node for %s", victim.host)
	}
	// The directory of a standby on its server is not the id of the catalog: ask the table of the standbys for it.
	var local int
	if err := leader.ServicePG("kingres_system").QueryRow(context.Background(), `SELECT instance_id FROM kingres_cp.standby WHERE group_id = $1 AND server_id = $2`, victim.group, victim.host).Scan(&local); err != nil {
		t.Fatalf("the local instance of the standby of group %d on %s: %v", victim.group, victim.host, err)
	}
	host.SetFaults(fault.Spec{PreloadRestartKill: []int{local}})
	task = putPreload(t, leader, []string{lib}, true)
	host.SetFaults(fault.Spec{})
	e, _ := task["error"].(map[string]any)
	if task["state"] != "failed" || e == nil || e["code"] != "preload_rolled_back" || !strings.Contains(e["message"].(string), "instance "+strconv.Itoa(victim.id)) {
		t.Fatalf("a cut restart: %v %v\n%s", task["state"], task["error"], leader.LogTail(3000))
	}
	steps := restartSteps(task)
	done := 0
	for _, s := range steps {
		switch {
		case s.instance == victim.id:
			if s.state != "failed" {
				t.Errorf("the cut step is %s", s.state)
			}
		case s.state == "done":
			done++
		}
	}
	if done == 0 {
		t.Errorf("an instance should have been restarted before the cut one: %+v", steps)
	}
	if !strings.Contains(e["message"].(string), strconv.Itoa(done+1)+" instances") {
		t.Errorf("the message does not count the instances restarted again (%d + the cut one): %v", done, e["message"])
	}
	// Every server has the previous list again, in the record, in its files and in its running instance; the cut instance is back.
	check("after the rollback", "")
	readNodes(t, leader)
	db := leader.ServicePG("kingres_system")
	defer func() { _ = db.Close(context.Background()) }()
	until(t, 3*time.Minute, "the cut standby to be ready again", func() bool {
		var n int
		err := db.QueryRow(context.Background(), `SELECT count(*) FROM kingres_cp.standby WHERE state = 'ready' AND instance_id = $1`, local).Scan(&n)
		return err == nil && n == 1
	})
	// And the cluster takes the change when the fault is gone: the whole list ends where it was asked to.
	task = putPreload(t, leader, []string{lib}, true)
	if task["state"] != "done" {
		t.Fatalf("adding again: %v %v", task["state"], task["error"])
	}
	check("after adding again", lib)
	if task = putPreload(t, leader, nil, true); task["state"] != "done" {
		t.Fatalf("removing again: %v %v", task["state"], task["error"])
	}
	check("at the end", "")
	names := make([]string, 0, len(nodes))
	for _, n := range nodes {
		names = append(names, strconv.Itoa(n.id))
	}
	sort.Strings(names)
	t.Logf("instances %s", strings.Join(names, ","))
}

// extraLibrary is a library that the registry lets an operator add and that is not in the fixed head: the one of the test hook of kingresd, or one of the
// registry that is shipped.
func extraLibrary() string {
	if l := os.Getenv("KINGRES_TEST_PRELOAD_LIBRARY"); l != "" {
		return l
	}
	for _, l := range extregistry.Default().PreloadLibraries() {
		if !strings.Contains(","+instance.PreloadLibraries+",", ","+l+",") {
			return l
		}
	}
	return ""
}
