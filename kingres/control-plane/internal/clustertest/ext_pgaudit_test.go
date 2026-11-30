// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// What an operator does to switch pgaudit on, through the REST API only, with the REAL files of the bundled extension: preload (restart), pgaudit.log on the configuration
// API at the cluster level, switch on in a database that has sharding on, an AUDIT line in the log of the node, switch off, undo. The plan agrees with the install: the
// database made with sharding off is refused by the plan (unsupportedHere) and by the request (422).

func TestPgauditSwitchOnThroughTheAPI(t *testing.T) {
	if os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("REAL-EXTENSION TESTS SKIPPED: the installation of this run has no files of the bundled extensions of a release build (KINGRES_TEST_REAL_EXTENSIONS=1 is not set); the release gate runs this test with it")
	}
	t.Log("REAL-EXTENSION TESTS RUN: pgaudit switched on through the API with the files of a release build (KINGRES_TEST_REAL_EXTENSIONS=1)")
	c := clustertest.Form(t, 3)
	waitStandbys(t, c, 1) // a standby that is copied while the preload list changes is not restarted by that change: start from a cluster that is complete
	leader := c.Leader()
	for _, d := range []map[string]any{
		{"name": "au", "sharding": map[string]any{"enabled": true, "bucketCount": 12}},
		{"name": "plain"},
	} {
		body := leader.Expect(202, "POST", "/databases", d)
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	}
	plan := func(db string) map[string]any {
		return leader.Expect(200, "POST", "/databases/"+db+"/extensions/pgaudit/switch-plan", map[string]any{"state": "on"})
	}

	// The parameter does not exist before the library is loaded: the settings cannot come first.
	pv := leader.Expect(200, "POST", "/config/changes/preview", map[string]any{"changes": []map[string]any{cfgChange("pgaudit.log", "cluster", "", "write,ddl")}})
	if pv["valid"] != false || !strings.Contains(fmt.Sprint(pv["problems"]), "config_parameter_unknown") {
		t.Fatalf("pgaudit.log before the preload: %v", pv)
	}
	// 1. the preload list, one restart; the remedy of the plan names the next step
	if p := plan("au"); p["allowed"] != false || !strings.Contains(blockerCodes(p), "libraryNotPreloaded") || !strings.Contains(fmt.Sprint(p["blockers"]), "Configuration page") {
		t.Fatalf("plan before the preload: %v", p)
	}
	if task := putPreload(t, leader, []string{"pgaudit"}, true); task["state"] != "done" {
		t.Fatalf("preload of pgaudit: %v %v\n%s", task["state"], task["error"], leader.LogTail(3000))
	}
	// 2. pgaudit.log at the cluster level; the plan asks for it until it is set
	if p := plan("au"); p["allowed"] != false || !strings.Contains(blockerCodes(p), "requirementMissing") || !strings.Contains(fmt.Sprint(p["blockers"]), "Configuration page") {
		t.Fatalf("plan with pgaudit.log = none: %v", p)
	}
	if b := cfgApply(t, leader, cfgChange("pgaudit.log", "cluster", "", "write,ddl")); b["state"] != "done" {
		for _, n := range c.Nodes {
			t.Logf("node %d log:\n%s\ninstances:\n%s", n.Index, n.LogTail(2500), n.InstanceLogs())
		}
		t.Fatalf("pgaudit.log: %v %v", b["state"], b["error"])
	}
	for _, n := range c.Nodes {
		if got := psScalar(t, n, "postgres", `current_setting('pgaudit.log')`); got != "write, ddl" && got != "write,ddl" {
			t.Errorf("node %d: pgaudit.log = %q", n.Index, got)
		}
	}
	// 3. the plan and the install agree: allowed where sharding is on, refused where it is off
	if p := plan("au"); p["allowed"] != true {
		t.Fatalf("plan in a database with sharding on: %v", p)
	}
	p := plan("plain")
	if p["allowed"] != false || !strings.Contains(blockerCodes(p), "unsupportedHere") {
		t.Fatalf("plan in a database with sharding off: %v", p)
	}
	if st, pr := leader.Do("POST", "/databases/plain/extensions", map[string]any{"name": "pgaudit"}, nil); st != 422 || pr["code"] != "unsupported_operation" {
		t.Fatalf("install in a database with sharding off: %d %v", st, pr)
	}
	body := leader.Expect(202, "POST", "/databases/au/extensions", map[string]any{"name": "pgaudit"})
	if res := leader.WaitTaskDone(clustertest.TaskID(body), 6*time.Minute); res["state"] != "done" {
		t.Fatalf("switching pgaudit on: %v\n%s", res["error"], leader.LogTail(3000))
	}
	for _, n := range c.Nodes {
		if got := psScalar(t, n, "au", `SELECT count(*) FROM pg_extension WHERE extname = 'pgaudit'`); got != "1" {
			t.Errorf("node %d: pgaudit installed: %s", n.Index, got)
		}
	}
	psExec(t, leader, "au", `CREATE TABLE audit_probe_t (id int)`)
	psExec(t, leader, "au", `INSERT INTO audit_probe_t VALUES (1)`)
	until(t, time.Minute, "the audit lines in the log of the node", func() bool {
		l := leader.InstanceLogs()
		return strings.Contains(l, "AUDIT: SESSION") && strings.Contains(l, "audit_probe_t")
	})
	// 4. off, and undo the setting and the preload list
	body = leader.Expect(202, "DELETE", "/databases/au/extensions/pgaudit", nil)
	if res := leader.WaitTaskDone(clustertest.TaskID(body), 6*time.Minute); res["state"] != "done" {
		t.Fatalf("switching pgaudit off: %v\n%s", res["error"], leader.LogTail(3000))
	}
	cfgApplyDone(t, leader, cfgChange("pgaudit.log", "cluster", "", nil))
	if task := putPreload(t, leader, nil, true); task["state"] != "done" {
		t.Fatalf("removing pgaudit from the list: %v %v", task["state"], task["error"])
	}
	for _, n := range c.Nodes {
		if got := psScalar(t, n, "postgres", `current_setting('shared_preload_libraries')`); strings.Contains(got, "pgaudit") {
			t.Errorf("node %d: shared_preload_libraries = %q", n.Index, got)
		}
	}
	if extra, _ := preloadLists(t, leader); len(extra) != 0 {
		t.Errorf("extra libraries left: %v", extra)
	}
}
