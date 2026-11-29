// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// INVESTIGATION (not a regression test yet): the preload list is changed right after the cluster is formed, while the standbys of the groups are still being
// copied. The test records, with times, what the topology, the task, the preload state, check_cluster and the alerts say, and what each standby has loaded.
func TestPreloadChangeWhileStandbysAreBeingCopied(t *testing.T) {
	if os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("REAL-EXTENSION TESTS SKIPPED: investigation test (KINGRES_TEST_REAL_EXTENSIONS=1)")
	}
	start := time.Now()
	lg := func(f string, a ...any) { t.Logf("[+%5.1fs] "+f, append([]any{time.Since(start).Seconds()}, a...)...) }
	c := clustertest.Form(t, 3)
	leader := c.Leader()
	topo := func(when string) {
		tp := topology(t, leader)
		var parts []string
		for g := 0; g < len(c.Nodes); g++ {
			var s []string
			for _, v := range tp[g] {
				s = append(s, fmt.Sprintf("%s:%s/%s", v.server, v.state, v.syncState))
			}
			parts = append(parts, fmt.Sprintf("g%d[%s]", g, strings.Join(s, ",")))
		}
		lg("topology %s: %s", when, strings.Join(parts, " "))
	}
	topo("after Form")
	// wait until a standby instance runs (its postmaster.pid exists) while the catalog does not list it yet: the window in which an operator can change the list
	until(t, 5*time.Minute, "a standby instance to run before it is listed", func() bool {
		for _, n := range c.Nodes {
			if m, _ := filepath.Glob(filepath.Join(n.DataDir, "instances", "10*", "pgdata", "postmaster.pid")); len(m) > 0 {
				lg("a standby instance runs on node %d: %v", n.Index, m)
				return true
			}
		}
		return false
	})
	topo("when the first standby instance runs")
	task := putPreload(t, leader, []string{"pgaudit"}, true)
	lg("preload task: %v %v", task["state"], task["error"])
	for _, s := range restartSteps(task) {
		lg("  restart step: instance %d (%s) on %s: %s", s.instance, s.role, s.server, s.state)
	}
	topo("after the preload task")
	waitStandbys(t, c, 1)
	topo("after all standbys stream")

	// what each instance has loaded and configured
	_, servers := preloadLists(t, leader)
	for id, s := range servers {
		lg("GET /cluster/preload %s: configured=%s running=%s pendingRestart=%v differs=%v", id, strs(s["configured"]), strs(s["running"]), s["pendingRestart"], s["differs"])
	}
	tp := topology(t, leader)
	missing := 0
	for g, v := range tp {
		for _, sb := range v {
			n := nodeOf(c, sb.server)
			var run, conf string
			conn, err := tryStandbyConn(n, g, sb.port, "postgres")
			if err != nil {
				lg("standby of group %d on %s: %v", g, sb.server, err)
				continue
			}
			_ = conn.QueryRow(context.Background(), `SHOW shared_preload_libraries`).Scan(&run)
			_ = conn.QueryRow(context.Background(), `SELECT coalesce(string_agg(setting, ','), '') FROM pg_file_settings WHERE name = 'shared_preload_libraries' AND applied`).Scan(&conf)
			_ = conn.Close(context.Background())
			lg("standby of group %d on %s: running=%q file=%q", g, sb.server, run, conf)
			if !strings.Contains(run, "pgaudit") {
				missing++
			}
		}
	}
	lg("standbys without the library loaded: %d", missing)

	// what the cluster says about it
	time.Sleep(20 * time.Second)
	sc := leader.ServicePG("kingres_system")
	rows, err := sc.Query(context.Background(), `SELECT t::text FROM kingres.check_cluster() t`)
	if err != nil {
		lg("check_cluster: %v", err)
	} else {
		for rows.Next() {
			var a string
			_ = rows.Scan(&a)
			lg("check_cluster: %s", a)
		}
		rows.Close()
	}
	al := leader.Expect(200, "GET", "/alerts", nil)
	for _, x := range anyList(al["items"]) {
		m := x.(map[string]any)
		lg("alert: kind=%v severity=%v state=%v message=%v", m["kind"], m["severity"], m["state"], m["message"])
	}
	// the operator's next step, as in the guide: pgaudit.log, then the settings apply on every instance
	b := cfgApply(t, leader, cfgChange("pgaudit.log", "cluster", "", "write,ddl"))
	lg("pgaudit.log apply: %v %v", b["state"], b["error"])
	// the next steps of the guide, as an operator who saw nothing wrong would do them
	body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "au", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
	leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	pl := leader.Expect(200, "POST", "/databases/au/extensions/pgaudit/switch-plan", map[string]any{"state": "on"})
	lg("plan of pgaudit: allowed=%v blockers=%v", pl["allowed"], blockerCodes(pl))
	if pl["allowed"] == true {
		body = leader.Expect(202, "POST", "/databases/au/extensions", map[string]any{"name": "pgaudit"})
		res := leader.WaitTaskDone(clustertest.TaskID(body), 6*time.Minute)
		lg("install of pgaudit: %v %v", res["state"], res["error"])
	}
	until(t, 4*time.Minute, "the alert evaluation (or give up)", func() bool {
		al := leader.Expect(200, "GET", "/alerts", nil)
		for _, x := range anyList(al["items"]) {
			m := x.(map[string]any)
			if m["kind"] == "preloadDiffers" || m["kind"] == "extensionDiffers" {
				lg("alert: kind=%v state=%v message=%v", m["kind"], m["state"], m["message"])
				return true
			}
		}
		return time.Since(start) > 330*time.Second
	})
	rows, err = sc.Query(context.Background(), `SELECT t::text FROM kingres.check_cluster() t`)
	if err == nil {
		for rows.Next() {
			var a string
			_ = rows.Scan(&a)
			lg("check_cluster (later): %s", a)
		}
		rows.Close()
	}
	if missing > 0 {
		t.Logf("REPRODUCED: %d standby instance(s) run without the library that the preload task reported as loaded", missing)
	}
}

// REGRESSION: a standby that is copied while the preload list changes. A second standby for every group is copied from servers that hold about 400 MB each, and the
// list is changed while the copies run. A standby whose configuration was rendered AFTER the list was written must have the library (the copy reads the list after
// pg_basebackup); one rendered before it is the remaining window (the restart order of the task does not name it): it is logged, and the second part of the fix
// (the read-back of every instance) is what closes it. NOTE: with about 400 MB the copies are over before the preload task writes its list (about 20 s after the
// request), so this run does not tell the old code from the new (checked: it passes with the old instance/standby.go too); the unit tests in instance/standby_preload_test.go
// do (they fail on the old code). The test is the end-to-end check that a change of the list during copies leaves every new standby with the library.
func TestPreloadChangeDuringTheCopyOfAStandby(t *testing.T) {
	if os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("REAL-EXTENSION TESTS SKIPPED: the installation of this run has no files of the bundled extensions of a release build (KINGRES_TEST_REAL_EXTENSIONS=1 is not set); the release gate runs this test with it")
	}
	start := time.Now()
	lg := func(f string, a ...any) { t.Logf("[+%5.1fs] "+f, append([]any{time.Since(start).Seconds()}, a...)...) }
	c := clustertest.Form(t, 3)
	waitStandbys(t, c, 1)
	leader := c.Leader()
	for _, n := range c.Nodes { // data to copy: about 400 MB on every server, in steps of 100 MB
		psExec(t, n, "postgres", `CREATE TABLE ballast (i int, pad text)`)
		for k := 0; k < 4; k++ {
			psExec(t, n, "postgres", `INSERT INTO ballast SELECT g, repeat('x', 1000) FROM generate_series(1, 100000) g`)
		}
		lg("ballast on node %d", n.Index)
	}
	lg("ballast made")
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
	if st, task, _ := leader.DoH("PATCH", "/settings/cluster", map[string]any{"defaultReplicaCount": 2}, map[string]string{"Prefer": "respond-async"}); st != 202 {
		t.Fatalf("raising the replica count: %d %v", st, task)
	}
	until(t, 2*time.Minute, "the copy of a second standby to begin", func() bool {
		for d := range dirs() {
			if !before[d] {
				return true
			}
		}
		return false
	})
	lg("a second standby is being copied")
	task := putPreload(t, leader, []string{"pgaudit"}, true)
	taskEnd := time.Now()
	lg("preload task: %v %v", task["state"], task["error"])
	if task["state"] != "done" {
		t.Fatalf("the preload change ended %v: %v", task["state"], task["error"])
	}
	waitStandbysFor(t, c, 2, 8*time.Minute)
	lg("every group has two standbys")
	late := 0
	for d := range dirs() {
		if before[d] {
			continue
		}
		conf := filepath.Join(d, "kingres-managed.conf")
		b, err := os.ReadFile(conf)
		if err != nil {
			t.Errorf("%s: %v", conf, err)
			continue
		}
		st, _ := os.Stat(conf)
		has := strings.Contains(string(b), "pgaudit")
		lg("new standby %s: library in its file=%v, file written %.1fs before the end of the task", d, has, taskEnd.Sub(st.ModTime()).Seconds())
		if !has && st.ModTime().After(taskEnd) {
			t.Errorf("%s was configured after the preload list was written and does not have the library", d)
		}
		if !has {
			late++
		}
	}
	if late > 0 {
		t.Logf("REMAINING WINDOW: %d standby(s) were configured before the list was written; only the read-back of every instance (part ii) reaches them", late)
	}
	for _, n := range c.Nodes {
		psExec(t, n, "postgres", `DROP TABLE ballast`)
	}
}
