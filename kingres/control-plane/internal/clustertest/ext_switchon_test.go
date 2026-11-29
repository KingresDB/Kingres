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
)

// What an operator does to switch pgaudit and pg_cron on, through the REST API only, with the REAL files of the bundled extensions (the release gate of 0.2.0 found that
// pg_cron could not be switched on at all: its settings are superuser-only and were refused, its database is postgres, and nobody could use the schema cron). The order
// is the one of the operator guide:
//
//	preload (restart) -> the settings of the extensions on the configuration API, at the cluster level (restart) -> switch on -> use -> switch off -> undo.
//
// On three servers and on a one-server install (no internal API, as the packages and the Docker quick start have it).

const (
	swUser = "sw_ops"
	swPass = "Switch-Ops-Passw0rd-1"
)

func swNeedReal(t *testing.T) {
	t.Helper()
	if os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("REAL-EXTENSION TESTS SKIPPED: the installation of this run has no files of the bundled extensions of a release build (KINGRES_TEST_REAL_EXTENSIONS=1 is not set); the release gate runs this test with it")
	}
	t.Log("REAL-EXTENSION TESTS RUN: pgaudit and pg_cron switched on through the API with the files of a release build (KINGRES_TEST_REAL_EXTENSIONS=1)")
}

func swPreview(n *clustertest.Node, changes ...map[string]any) map[string]any {
	return n.Expect(200, "POST", "/config/changes/preview", map[string]any{"changes": changes})
}

// swProblems returns the codes of the problems of a preview.
func swProblems(p map[string]any) string {
	var out []string
	for _, x := range anyList(p["problems"]) {
		m := x.(map[string]any)
		out = append(out, fmt.Sprint(m["code"]))
	}
	return strings.Join(out, ",")
}

func swPlan(n *clustertest.Node, db, ext, state string) map[string]any {
	return n.Expect(200, "POST", "/databases/"+db+"/extensions/"+ext+"/switch-plan", map[string]any{"state": state})
}

func swRestartPending(t *testing.T, n *clustertest.Node) {
	t.Helper()
	body := n.Expect(202, "POST", "/config/restarts", map[string]any{"acknowledgeDowntime": true})
	if done := n.WaitTask(clustertest.TaskID(body), 10*time.Minute); done["state"] != "done" {
		t.Fatalf("restart of the pending servers: %v %v\n%s", done["state"], done["error"], n.LogTail(3000))
	}
}

func swSwitch(t *testing.T, n *clustertest.Node, db, ext string, on bool) {
	t.Helper()
	var body map[string]any
	if on {
		body = n.Expect(202, "POST", "/databases/"+db+"/extensions", map[string]any{"name": ext})
	} else {
		body = n.Expect(202, "DELETE", "/databases/"+db+"/extensions/"+ext, nil)
	}
	if res := n.WaitTaskDone(clustertest.TaskID(body), 6*time.Minute); res["state"] != "done" {
		t.Fatalf("switching %s (on=%v) in %s: %v\n%s", ext, on, db, res["error"], n.LogTail(3000))
	}
}

func swSwitchOn(t *testing.T, leader *clustertest.Node, all []*clustertest.Node) {
	t.Helper()
	// two databases: one with sharding on, one with sharding off
	body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "cr", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
	leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	body = leader.Expect(202, "POST", "/databases", map[string]any{"name": "plain"})
	leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)

	// A database administrator that is not kingres_admin cannot use the opening: the configuration API needs kingres_admin.
	leader.Expect(201, "POST", "/roles", map[string]any{"name": swUser, "password": swPass, "clusterRoles": []string{"kingres_ops"}})

	// Before the library is loaded the parameters do not exist: the answer says so (the order of the guide starts with the preload).
	p := swPreview(leader, cfgChange("cron.use_background_workers", "cluster", "", "on"))
	if p["valid"] != false || swProblems(p) != "config_parameter_unknown" {
		t.Fatalf("a setting of a library that is not loaded: %v", p)
	}
	// No extension can be switched on in the database that has sharding off, and the plan says so, for both.
	for _, ext := range []string{"pgaudit", "pg_cron"} {
		pl := swPlan(leader, "plain", ext, "on")
		if pl["allowed"] != false || !strings.Contains(blockerCodes(pl), "unsupportedHere") {
			t.Fatalf("plan of %s in a database with sharding off: %v", ext, pl)
		}
		if st, pr := leader.Do("POST", "/databases/plain/extensions", map[string]any{"name": ext}, nil); st != 422 || pr["code"] != "unsupported_operation" {
			t.Fatalf("install of %s in a database with sharding off: %d %v", ext, st, pr)
		}
	}

	// 1. the preload list (one restart)
	if task := putPreload(t, leader, []string{"pgaudit", "pg_cron"}, true); task["state"] != "done" {
		for _, n := range all {
			t.Logf("node %d instances:\n%s", n.Index, n.InstanceLogs())
		}
		t.Fatalf("preload of pgaudit and pg_cron: %v %v\n%s", task["state"], task["error"], leader.LogTail(3000))
	}
	_, pls := preloadLists(t, leader)
	t.Logf("preload state after the first restart: %v", pls)
	for _, n := range all {
		t.Logf("node %d shared_preload_libraries = %s", n.Index, psScalar(t, n, "postgres", `current_setting('shared_preload_libraries')`))
	}
	// the plans now ask for the settings, and say how to set them
	pl := swPlan(leader, "cr", "pg_cron", "on")
	if pl["allowed"] != false || !strings.Contains(blockerCodes(pl), "requirementMissing") || strings.Contains(blockerCodes(pl), "libraryNotPreloaded") {
		t.Fatalf("plan of pg_cron after the preload: %v", pl)
	}
	if !strings.Contains(fmt.Sprint(pl["blockers"]), "Configuration page") {
		t.Errorf("the remedy does not name the Configuration page: %v", pl["blockers"])
	}

	// 2. the settings. What the policy refuses:
	for _, c := range []struct {
		change map[string]any
		codes  string
	}{
		{cfgChange("cron.use_background_workers", "cluster", "", "off"), "config_value_invalid"},
		{cfgChange("cron.max_running_jobs", "cluster", "", "5"), "config_value_invalid"},
		{cfgChange("cron.max_running_jobs", "cluster", "", "many"), "config_value_invalid"},
		{cfgChange("cron.database_name", "cluster", "", "postgres"), "config_value_invalid"},
		{cfgChange("cron.database_name", "cluster", "", "plain"), "config_value_invalid"}, // sharding off
		{cfgChange("cron.database_name", "cluster", "", "nosuchdb"), "config_value_invalid"},
		{cfgChange("cron.database_name", "cluster", "", "cr'; ALTER SYSTEM SET x = 1; --"), "config_value_invalid"},
		{cfgChange("cron.host", "cluster", "", "x"), "config_parameter_refused"}, // hidden, and not named by the registry
		{cfgChange("cron.log_run", "cluster", "", "off"), "config_parameter_refused"},
		{cfgChange("cron.use_background_workers", "server", leader.Host, "on"), "config_level_not_allowed"},
		{cfgChange("cron.database_name", "database", "cr", "cr"), "config_level_not_allowed"},
	} {
		pv := swPreview(leader, c.change)
		if pv["valid"] != false || swProblems(pv) != c.codes {
			t.Errorf("%v: %v", c.change, pv)
		}
		if st, pr := leader.Do("POST", "/config/changes", map[string]any{"changes": []map[string]any{c.change}}, nil); st < 400 {
			t.Errorf("%v: applied with %d %v", c.change, st, pr)
		}
	}
	// a role that is not kingres_admin gets 403 from the same calls
	admin := leader.Token
	if !leader.Login(swUser, swPass) {
		t.Fatal("the test role cannot sign in")
	}
	for _, path := range []string{"/config/changes/preview", "/config/changes"} {
		if st, _ := leader.Do("POST", path, map[string]any{"changes": []map[string]any{cfgChange("cron.max_running_jobs", "cluster", "", "2")}}, nil); st != 403 {
			t.Errorf("%s as a role without kingres_admin: %d", path, st)
		}
	}
	leader.Token = admin

	// the right values, with the audit classes, in one change; every server must get them
	good := []map[string]any{
		cfgChange("cron.use_background_workers", "cluster", "", "on"),
		cfgChange("cron.max_running_jobs", "cluster", "", "4"),
		cfgChange("cron.database_name", "cluster", "", "cr"),
		cfgChange("pgaudit.log", "cluster", "", "write,ddl"),
	}
	pv := swPreview(leader, good...)
	if pv["valid"] != true {
		t.Fatalf("the settings of the extensions are refused: %v", pv)
	}
	if len(anyList(pv["restartServerIds"])) != len(all) {
		t.Errorf("the preview says that %v need a restart, want every server: %v", pv["restartServerIds"], pv)
	}
	if b := cfgApply(t, leader, good...); b["state"] != "done" {
		for _, n := range all {
			t.Logf("node %d log:\n%s\ninstances:\n%s", n.Index, n.LogTail(2500), n.InstanceLogs())
		}
		t.Fatalf("the settings: %v %v", b["state"], b["error"])
	}
	for _, name := range []string{"cron.use_background_workers", "cron.max_running_jobs", "cron.database_name"} {
		par := cfgParam(t, leader, name)
		if par["kind"] != "settable" || par["restartRequired"] != true || par["hidden"] != false {
			t.Errorf("%s: %v", name, par)
		}
		for _, s := range anyList(par["servers"]) {
			if m := s.(map[string]any); m["state"] != "pendingRestart" {
				t.Errorf("%s on %v: %v", name, m["serverId"], m)
			}
		}
	}
	// the plan still refuses until the restart has made the settings the running ones
	if pl := swPlan(leader, "cr", "pg_cron", "on"); pl["allowed"] != false {
		t.Fatalf("plan of pg_cron before the second restart: %v", pl)
	}
	// 3. the second restart, through the restart operation of the configuration
	swRestartPending(t, leader)
	for _, n := range all {
		for name, want := range map[string]string{"cron.use_background_workers": "on", "cron.max_running_jobs": "4", "cron.database_name": "cr"} {
			if got := psScalar(t, n, "postgres", `current_setting('`+name+`')`); got != want {
				t.Errorf("node %d: %s = %q, want %q", n.Index, name, got, want)
			}
		}
	}
	// the settings are in the history of the changes like any other
	if hist := leader.Expect(200, "GET", "/config/changes", nil); !strings.Contains(fmt.Sprint(hist), "cron.database_name") {
		t.Errorf("the history of the changes does not show cron.database_name: %v", hist)
	}

	// 4. switch on. The plan agrees with the install: pg_cron only in the database that cron.database_name names, nothing in the database with sharding off.
	if pl := swPlan(leader, "cr", "pg_cron", "on"); pl["allowed"] != true {
		t.Fatalf("plan of pg_cron in cr: %v", pl)
	}
	if pl := swPlan(leader, "plain", "pg_cron", "on"); pl["allowed"] != false {
		t.Fatalf("plan of pg_cron in plain: %v", pl)
	}
	if pl := swPlan(leader, "cr", "pgaudit", "on"); pl["allowed"] != true {
		t.Fatalf("plan of pgaudit in cr: %v", pl)
	}
	swSwitch(t, leader, "cr", "pgaudit", true)
	psExec(t, leader, "cr", `CREATE TABLE audit_probe_t (id int)`)
	psExec(t, leader, "cr", `INSERT INTO audit_probe_t VALUES (1)`)
	until(t, time.Minute, "the audit lines in the log of the node", func() bool {
		l := leader.InstanceLogs()
		return strings.Contains(l, "AUDIT: SESSION") && strings.Contains(l, "audit_probe_t")
	})
	swSwitch(t, leader, "cr", "pg_cron", true)
	// the extension is on the map group primary only (placement mapGroup), the schema grant is there
	if got := psScalar(t, leader, "cr", `SELECT count(*) FROM pg_extension WHERE extname = 'pg_cron'`); got != "1" {
		t.Errorf("pg_cron on the map group primary: %s", got)
	}
	for _, n := range all {
		if n == leader {
			continue
		}
		if got := psScalar(t, n, "cr", `SELECT count(*) FROM pg_extension WHERE extname = 'pg_cron'`); got != "0" {
			t.Errorf("node %d has pg_cron, the placement is the map group only: %s", n.Index, got)
		}
	}
	if got := psScalar(t, leader, "cr", `has_schema_privilege('kingres_admin', 'cron', 'USAGE')::text || ' ' || has_schema_privilege('public', 'cron', 'USAGE')::text`); got != "true false" {
		t.Errorf("USAGE on the schema cron for kingres_admin and public: %q", got)
	}

	// 5. the administrator role schedules a job and it runs, here, as that role; what it may not do
	ctx := context.Background()
	rc, err := leader.PG(ctx, clustertest.AdminUser, clustertest.AdminPass, "cr")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close(ctx) }()
	var jobID int64
	if err := rc.QueryRow(ctx, `SELECT cron.schedule('sw_probe', '1 seconds', 'SELECT 1')`).Scan(&jobID); err != nil {
		t.Fatalf("the administrator role cannot schedule a job: %v", err)
	}
	until(t, 90*time.Second, "the job to run and succeed", func() bool {
		var n int
		if err := rc.QueryRow(ctx, `SELECT count(*) FROM cron.job_run_details WHERE jobid = $1::bigint AND status = 'succeeded' AND username = current_user`, jobID).Scan(&n); err != nil {
			return false
		}
		return n > 0
	})
	var users int
	if err := rc.QueryRow(ctx, `SELECT count(DISTINCT username) FROM cron.job`).Scan(&users); err != nil || users != 1 {
		t.Errorf("cron.job shows %d users to the administrator role: %v", users, err)
	}
	if _, err := rc.Exec(ctx, `SELECT cron.schedule_in_database('sw_other', '1 seconds', 'SELECT 1', 'postgres', 'kingresd')`); err == nil {
		t.Error("the administrator role scheduled a job for another role")
	}
	if _, err := rc.Exec(ctx, `SELECT cron.alter_job($1::bigint, schedule => '5 seconds')`, jobID); err == nil {
		t.Error("the administrator role can call cron.alter_job")
	}
	if _, err := rc.Exec(ctx, `SELECT cron.unschedule($1::bigint)`, jobID); err != nil {
		t.Errorf("unschedule: %v", err)
	}
	// a role that is not in kingres_admin cannot use the schema
	oc, err := leader.PG(ctx, swUser, swPass, "cr")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = oc.Close(ctx) }()
	if _, err := oc.Exec(ctx, `SELECT cron.schedule('sw_denied', '1 seconds', 'SELECT 1')`); err == nil {
		t.Error("a role without kingres_admin scheduled a job")
	}

	// 6. switch both off; the schema and with it the grant are gone
	swSwitch(t, leader, "cr", "pg_cron", false)
	swSwitch(t, leader, "cr", "pgaudit", false)
	if got := psScalar(t, leader, "cr", `(SELECT count(*) FROM pg_namespace WHERE nspname = 'cron')::text || ' ' || (SELECT count(*) FROM pg_extension WHERE extname IN ('pg_cron', 'pgaudit'))::text`); got != "0 0" {
		t.Errorf("after switching off: %s", got)
	}

	// 7. undo the settings and the preload list; nothing stays pending, nothing stays stored
	cfgApplyDone(t, leader,
		cfgChange("cron.use_background_workers", "cluster", "", nil), cfgChange("cron.max_running_jobs", "cluster", "", nil),
		cfgChange("cron.database_name", "cluster", "", nil), cfgChange("pgaudit.log", "cluster", "", nil))
	if task := putPreload(t, leader, nil, true); task["state"] != "done" {
		t.Fatalf("removing the libraries: %v %v\n%s", task["state"], task["error"], leader.LogTail(3000))
	}
	if extra, _ := preloadLists(t, leader); len(extra) != 0 {
		t.Errorf("extra libraries left: %v", extra)
	}
	for _, n := range all {
		if got := psScalar(t, n, "postgres", `current_setting('shared_preload_libraries')`); strings.Contains(got, "pg_cron") || strings.Contains(got, "pgaudit") {
			t.Errorf("node %d: shared_preload_libraries = %q", n.Index, got)
		}
	}
	if sum := leader.Expect(200, "GET", "/config/summary", nil); len(anyList(sum["serversPendingRestart"])) != 0 {
		t.Errorf("servers still wait for a restart: %v", sum)
	}
}

func TestPgCronAndPgauditSwitchOnThroughTheAPIOnThreeServers(t *testing.T) {
	swNeedReal(t)
	c := clustertest.Form(t, 3)
	waitStandbys(t, c, 1) // a standby that is copied while the preload list changes is not restarted by that change: start from a cluster that is complete
	swSwitchOn(t, c.Leader(), c.Nodes)
}

func TestPgCronAndPgauditSwitchOnThroughTheAPIOnAOneServerInstall(t *testing.T) {
	swNeedReal(t)
	c := clustertest.New(t, 1)
	n := c.Leader()
	n.Extra = []string{"-internal-listen="}
	n.Start()
	n.InitCluster("single-switchon")
	swSwitchOn(t, n, []*clustertest.Node{n})
}
