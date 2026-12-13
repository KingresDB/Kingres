// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scram"
)

// Issues 75 and 76: a role made with SQL on one server is not on the others. A database create with it as the owner is refused at once and says how to
// make the role known; a role made with a ready SCRAM-SHA-256 verifier signs in with its original password on every server.
func TestOwnerRoleOnEveryServerAndTheVerifierRoute(t *testing.T) {
	if !clustertest.Available() {
		t.Skip("no cluster environment")
	}
	c := clustertest.Form(t, 2)
	leader, other := c.Nodes[0], c.Nodes[1]
	ctx := context.Background()

	// 76: a role by verifier; a wrong format is refused, and the original password works on both servers.
	verifier, err := scram.VerifierWithSalt("Original-Password-1", []byte("0123456789abcdef"), 4096)
	if err != nil {
		t.Fatal(err)
	}
	if st, b := leader.Do("POST", "/roles", map[string]any{"name": "migrated", "passwordVerifier": "md5" + strings.Repeat("a", 32)}, nil); st != 400 || strings.Contains(fmt.Sprint(b), "md5aaaa") {
		t.Fatalf("an md5 verifier: %d %v", st, b)
	}
	if st, b := leader.Do("POST", "/roles", map[string]any{"name": "migrated", "password": "Another-Password-1", "passwordVerifier": verifier}, nil); st != 400 {
		t.Fatalf("a password and a verifier: %d %v", st, b)
	}
	leader.Expect(201, "POST", "/roles", map[string]any{"name": "migrated", "passwordVerifier": verifier})
	for _, n := range c.Nodes {
		var ok bool
		for end := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
			db, err := n.PG(ctx, "migrated", "Original-Password-1", "postgres")
			if err == nil {
				_ = db.Close(ctx)
				ok = true
				break
			}
			if time.Now().After(end) {
				t.Fatalf("node %d: the role made by verifier cannot sign in with its password: %v", n.Index, err)
			}
		}
		if !ok {
			t.Fatal("unreachable")
		}
	}

	// 75: a role made with SQL by an administrator on the leader only.
	adm := leader.MustPG(clustertest.AdminUser, clustertest.AdminPass, "postgres")
	if _, err := adm.Exec(ctx, "CREATE ROLE app_owner LOGIN"); err != nil {
		t.Fatalf("CREATE ROLE app_owner: %v", err)
	}
	st, b := leader.Do("POST", "/databases", map[string]any{"name": "d75", "general": map[string]any{"owner": "app_owner"}}, nil)
	detail := fmt.Sprint(b["detail"])
	if st != 422 || b["code"] != "unprocessable" || !strings.Contains(detail, other.Host) || !strings.Contains(detail, "app_owner") || !strings.Contains(detail, "PATCH /api/v1/roles/app_owner") {
		t.Fatalf("a create with an owner that the other server lacks: %d %v", st, b)
	}
	leader.Expect(200, "PATCH", "/roles/app_owner", map[string]any{"connectionLimit": -1})
	od := other.MustPG(clustertest.AdminUser, clustertest.AdminPass, "postgres")
	var n int
	for end := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
		if err := od.QueryRow(ctx, "SELECT count(*) FROM pg_roles WHERE rolname = 'app_owner'").Scan(&n); err == nil && n == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the PATCH did not copy the role to %s", other.Host)
		}
	}
	body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "d75", "general": map[string]any{"owner": "app_owner"}})
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
}

// Issue 77: pg_prewarm needs 10 worker slots. The plan says so, the change is refused while the server runs 8, and a max_worker_processes that waits for
// a restart counts: one restart applies the setting and the list.
func TestPreloadCountsAStagedMaxWorkerProcesses(t *testing.T) {
	if !clustertest.Available() {
		t.Skip("no cluster environment")
	}
	if os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("REAL-EXTENSION TESTS SKIPPED: needs the files of the bundled extensions (KINGRES_TEST_REAL_EXTENSIONS=1 with the files of a release build)")
	}
	c := clustertest.Form(t, 1)
	leader := c.Leader()
	plan := func() map[string]any {
		return leader.Expect(200, "POST", "/cluster/preload/plan", map[string]any{"libraries": []string{"pg_prewarm"}})
	}
	p := plan()
	blockers := anyList(p["blockers"])
	if p["allowed"] != false || len(blockers) != 1 || blockers[0].(map[string]any)["code"] != "preloadWorkerSlots" {
		t.Fatalf("the plan with 8 slots: %v", p)
	}
	task := putPreload(t, leader, []string{"pg_prewarm"}, true)
	if e, _ := task["error"].(map[string]any); task["state"] != "failed" || e == nil || e["code"] != "preload_worker_slots" {
		t.Fatalf("the change with 8 slots: %v %v", task["state"], task["error"])
	}
	cfgApply(t, leader, cfgChange("max_worker_processes", "cluster", "", "16"))
	if p := plan(); p["allowed"] != true {
		t.Fatalf("the plan with a staged 16: %v", p)
	}
	task = putPreload(t, leader, []string{"pg_prewarm"}, true)
	if task["state"] != "done" {
		t.Fatalf("the change with a staged 16: %v %v", task["state"], task["error"])
	}
	db := leader.ServicePG("postgres")
	defer func() { _ = db.Close(context.Background()) }()
	var mwp, libs string
	if err := db.QueryRow(context.Background(), "SELECT current_setting('max_worker_processes'), current_setting('shared_preload_libraries')").Scan(&mwp, &libs); err != nil {
		t.Fatal(err)
	}
	if mwp != "16" || !strings.Contains(libs, "pg_prewarm") {
		t.Fatalf("after one restart: max_worker_processes %s, libraries %s", mwp, libs)
	}
}
