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

// The preload list on a ONE-server install, which is what the packages and the Docker quick start give: kingresd runs without its internal API
// (no "internal-listen" in the settings of a package), so there is no peer, no membership and no fan-out. The change of the list must still run on
// this server's own instance: the task used to fail at its first step with "this server has no managed instance", so pgaudit and pg_cron could not
// be switched on through the API on such an install.

// singleServerPreload makes a one-server cluster without the internal API; restartFirst restarts kingresd between the setup and the first call.
func singleServerPreload(t *testing.T, restartFirst, noSharding bool) {
	t.Helper()
	hook := os.Getenv("KINGRES_TEST_PRELOAD_LIBRARY") != ""
	if !hook && os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("REAL-EXTENSION TESTS SKIPPED: no test hook library and no files of the bundled extensions (KINGRES_TEST_REAL_EXTENSIONS=1 with the files of a release build)")
	}
	lib := extraLibrary()
	if lib == "" {
		t.Skip("no library outside the fixed head of the preload list and no test hook (KINGRES_TEST_PRELOAD_LIBRARY)")
	}
	c := clustertest.New(t, 1)
	n := c.Leader()
	n.Extra = []string{"-internal-listen="}
	n.Start()
	if noSharding {
		// No kingres_shard: the catalog of the instances (kingres.node) does not exist, the order of the restarts is this server's own instances.
		n.InitClusterWith("single-preload", map[string]any{"features": map[string]any{"sharding": false, "ledger": false}})
	} else {
		n.InitCluster("single-preload")
	}
	if ov := n.Expect(200, "GET", "/cluster", nil); hook && (ov["unsupported"] != true || !strings.Contains(fmt.Sprint(ov["unsupportedReasons"]), "built for the tests")) {
		t.Skip("the kingresd of this run was not built with the tag kingres_testhooks (run-integration.ps1 does)")
	}
	if restartFirst {
		n.Stop()
		if !n.WaitExit(time.Minute) {
			t.Fatal("kingresd did not stop")
		}
		n.Start()
		if !n.Login(clustertest.AdminUser, clustertest.AdminPass) {
			t.Fatal("the administrator cannot sign in after the restart")
		}
	}
	_, servers := preloadLists(t, n)
	if len(servers) != 1 {
		t.Fatalf("%d servers in the preload state, want 1: %v", len(servers), servers)
	}
	fixed := strs(servers[n.Host]["running"])
	if !strings.HasPrefix(fixed, "kingres_shard,kingres_ledger") {
		t.Fatalf("the fixed head %q", fixed)
	}
	// What the running instance says, not only what the API reports (a new connection each time: the instance restarts).
	shared := func() string {
		db := n.ServicePG("postgres")
		defer func() { _ = db.Close(context.Background()) }()
		var s string
		if err := db.QueryRow(context.Background(), "SHOW shared_preload_libraries").Scan(&s); err != nil {
			t.Fatalf("shared_preload_libraries: %v", err)
		}
		return strings.ReplaceAll(s, " ", "")
	}
	check := func(what, wantExtra string) {
		t.Helper()
		extra, servers := preloadLists(t, n)
		if strings.Join(extra, ",") != wantExtra {
			t.Fatalf("%s: extra %v, want %q", what, extra, wantExtra)
		}
		want := fixed
		if wantExtra != "" {
			want = fixed + "," + wantExtra
		}
		s := servers[n.Host]
		if strs(s["configured"]) != want || strs(s["running"]) != want || s["pendingRestart"] != false || s["differs"] != false {
			t.Fatalf("%s: server %+v, want %s", what, s, want)
		}
		if got := shared(); got != want {
			t.Fatalf("%s: shared_preload_libraries = %q, want %q", what, got, want)
		}
	}
	for _, step := range []struct {
		what  string
		libs  []string
		extra string
	}{{"adding", []string{lib}, lib}, {"removing", nil, ""}} {
		task := putPreload(t, n, step.libs, true)
		if task["state"] != "done" {
			t.Fatalf("%s: %v %v\n%s", step.what, task["state"], task["error"], n.LogTail(3000))
		}
		if steps := restartSteps(task); len(steps) != 1 || steps[0].state != "done" {
			t.Fatalf("%s: the one instance should be restarted by one step: %+v", step.what, steps)
		}
		check("after "+step.what, step.extra)
	}
}

func TestPreloadChangeOnAOneServerInstall(t *testing.T) { singleServerPreload(t, false, false) }

func TestPreloadChangeOnAOneServerInstallAfterARestartOfKingresd(t *testing.T) {
	singleServerPreload(t, true, false)
}

// A one-server cluster made with sharding off has no catalog of instances; the change must still work end to end (check, write, the restart of the
// instance, the record, the undo).
func TestPreloadChangeOnAOneServerClusterWithoutSharding(t *testing.T) {
	singleServerPreload(t, false, true)
}

// The other operations that used the handle on the local instance, on a server without the internal API: a role is made and signs in, and an extension is
// installed through the API.
func TestRoleAndExtensionOnAServerWithoutTheInternalAPI(t *testing.T) {
	c := clustertest.New(t, 1)
	n := c.Leader()
	n.Extra = []string{"-internal-listen="}
	n.Start()
	n.InitCluster("single-role")
	mkRole(t, n, "alice", markerPassword, "kingres_readonly")
	cn := n.MustPG("alice", markerPassword, "postgres")
	_ = cn.Close(context.Background())
	body := n.Expect(202, "POST", "/databases", map[string]any{"name": "ctb", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
	n.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	body = n.Expect(202, "POST", "/databases/ctb/extensions", map[string]any{"name": "pgcrypto"})
	n.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
}
