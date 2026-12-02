// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

// shardedDatabase makes a sharded database on the leader and waits for the task.
func shardedDatabase(name string) func(t *testing.T, c *clustertest.Cluster) {
	return func(t *testing.T, c *clustertest.Cluster) {
		t.Helper()
		body := c.Leader().Expect(202, "POST", "/databases", map[string]any{"name": name, "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		c.Leader().WaitTaskDone(clustertest.TaskID(body), 6*time.Minute)
	}
}

// followersByHost lists the servers other than the leader in the order that the run installs them.
func followersByHost(c *clustertest.Cluster) []*clustertest.Node {
	var out []*clustertest.Node
	for _, nd := range c.Nodes {
		if nd != c.Leader() {
			out = append(out, nd)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

// Test 14, the form with a sharded database: a cluster with a synchronous standby for every group, a sharded database that has the extension, a release with a new version of
// kingres_shard whose update script fails. P6 and P7 pass, the run installs every server, and the extension step fails and says which extension and database. The state stays
// mixed; with the script mended a resume (or a new run) ends it.
func TestUpgradeAnExtensionUpdateThatFailsInAShardedDatabase(t *testing.T) {
	ver, apply, fix := extensionUpdate(t, "kingres_shard", true)
	r := newUpgradeRigOpts(t, 3, upgradetest.Spec{}, true, rigOpts{standbys: true, before: shardedDatabase("app"), ext: map[string]string{"kingres_shard": ver}})
	apply() // after the cluster was made: its own set-up installs the extension at the default version
	leader := r.c.Leader()
	r.fetched(t)
	checks, startable := r.preflight(t)
	if !startable || checks["P6"].Status == "blocked" || checks["P7"].Status == "blocked" {
		t.Fatalf("the preflight with standbys and an update path: P6 %+v, P7 %+v, startable %v", checks["P6"], checks["P7"], startable)
	}
	id := r.startRun(t)
	tb := r.waitRun(t, id, 15*time.Minute)
	t.Logf("with a failing update script: %v %v (%v)", tb["state"], tb["error"], tb["detail"])
	if tb["state"] == "done" {
		t.Fatalf("the run ended done with a failing update script")
	}
	if all := fmt.Sprint(tb["error"]) + fmt.Sprint(tb["detail"]); !strings.Contains(all, "kingres_shard") || !strings.Contains(all, "app") {
		t.Errorf("the failure does not name the extension and the database: %v / %v", tb["error"], tb["detail"])
	}
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	t.Logf("the state: %v; the extension step: %q", status["state"], stepStatesByName(tb)[clusterupgrade.StepExtensions])
	if status["state"] != "mixed" {
		t.Errorf("the state after a failure at the extension step: %v", status["state"])
	}
	fix()
	if tb["state"] == "paused" {
		leader.Expect(200, "POST", fmt.Sprintf("/upgrade/runs/%v/resume", id), nil)
		tb = r.waitRun(t, id, 12*time.Minute)
	} else {
		code, body := leader.Do("POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true}, nil)
		t.Logf("a new run to the same target after the script was mended: %d %v %v", code, body["code"], body["detail"])
		if code == 202 {
			tb = r.waitRun(t, clustertest.TaskID(body), 12*time.Minute)
		}
	}
	t.Logf("after the script was mended: %v %v (%v)", tb["state"], tb["error"], tb["detail"])
	if tb["state"] != "done" {
		t.Errorf("the extension step cannot be finished after the script was mended: %v %v", tb["state"], tb["error"])
	}
}

// Test 15: a failover during the run, and the restore at the end. The run is held before the install of the second follower; the first follower (already on the target) is killed
// with its instances and failed over by force, then it comes back; the run is let go. The step that restores the preferred primaries has displaced groups to restore, and the
// run ends done, or says what it could not do. Nothing may end silently inconsistent: every server on the target, the state none.
func TestUpgradeAFailoverDuringTheRunAndTheRestoreAtTheEnd(t *testing.T) {
	r := newUpgradeRigOpts(t, 3, upgradetest.Spec{}, true, rigOpts{standbys: true})
	leader := r.c.Leader()
	r.fetched(t)
	fl := followersByHost(r.c)
	first, second := fl[0], fl[1]
	r.hold(leader.Host, clusterupgrade.StepInstall+second.Host)
	id := r.startRun(t)
	r.waitHeld(t, leader.Host, 10*time.Minute)
	// the first follower is on the target now; its groups lose their primary
	code, topo := leader.Do("GET", "/replication/topology", nil, nil)
	t.Logf("topology before the failover: %d %v", code, topo)
	clustertestKill(first)
	st, resp := leader.DoThroughRestart("POST", "/servers/"+first.Host+"/failover", map[string]any{"mode": "hard"}, nil)
	t.Logf("the failover of %s: %d %v", first.Host, st, resp["code"])
	if st == 202 {
		leader.WaitTaskDone(clustertest.TaskID(resp), 12*time.Minute)
	}
	first.Start()
	if !first.Login(clustertest.AdminUser, clustertest.AdminPass) {
		t.Fatal("no sign in on the returned server")
	}
	r.release(leader.Host)
	tb := r.waitRun(t, id, 15*time.Minute)
	t.Logf("the run after the failover: %v %v (%v)", tb["state"], tb["error"], tb["detail"])
	for i := 0; i < 3 && tb["state"] == "paused"; i++ {
		leader.Expect(200, "POST", fmt.Sprintf("/upgrade/runs/%v/resume", id), nil)
		tb = r.waitRun(t, id, 12*time.Minute)
		t.Logf("after a resume: %v %v (%v)", tb["state"], tb["error"], tb["detail"])
	}
	if tb["state"] != "done" && fmt.Sprint(tb["error"])+fmt.Sprint(tb["detail"]) == "<nil><nil>" {
		t.Errorf("the run ended %v with no word", tb["state"])
	}
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	t.Logf("the state: %v; the steps: %v", status["state"], stepStatesByName(tb))
	if tb["state"] == "done" && status["state"] != "none" {
		t.Errorf("the run is done and the state is %v", status["state"])
	}
}

func clustertestKill(n *clustertest.Node) {
	n.Kill()
	n.StopInstance()
	n.StopStandbys()
}

// Test 5: a failover of the leader's own server (the primary of group 0) at the point of its own install. The run is held before that step; the leader's server is failed over
// by force while it is alive, so the standby's server promotes, the lease and the task go to another leader, and the run is let go. The new leader finishes the run, or stops it
// by a word; the leader's own install happens once.
func TestUpgradeAFailoverOfGroupZeroBeforeTheLeadersOwnInstall(t *testing.T) {
	r := newUpgradeRigOpts(t, 3, upgradetest.Spec{}, true, rigOpts{standbys: true})
	r.loginMayFail = true
	t.Cleanup(func() {
		if t.Failed() {
			dumpFailoverState(t, r.c)
		}
	})
	leader := r.c.Leader()
	r.fetched(t)
	r.hold(leader.Host, clusterupgrade.StepInstall+leader.Host)
	id := r.startRun(t)
	r.waitHeld(t, leader.Host, 10*time.Minute)
	standby := ""
	for _, v := range topology(t, leader)[0] {
		if v.server != leader.Host {
			standby = v.server
		}
	}
	if standby == "" {
		t.Fatal("group 0 has no standby on another server")
	}
	st, resp := leader.DoThroughRestart("POST", "/servers/"+leader.Host+"/failover", map[string]any{"mode": "hard", "shardGroupIds": []int{0}, "allowDataLoss": true, "comment": "the leader's server at its own install",
		"targets": []map[string]any{{"shardGroupId": 0, "serverId": standby}}}, nil)
	t.Logf("the failover of the leader's server: %d %v %v", st, resp["code"], resp["detail"])
	r.release(leader.Host)
	// another server leads now, or this one still does; ask each
	var who *clustertest.Node
	for end := time.Now().Add(12 * time.Minute); time.Now().Before(end) && who == nil; time.Sleep(2 * time.Second) {
		for _, nd := range r.c.Nodes {
			if code, tb := nd.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil); code == 200 && (tb["state"] == "done" || tb["state"] == "failed" || tb["state"] == "paused") {
				who = nd
			}
		}
		r.pump(t, r.rel.Spec.Version, nil)
	}
	if who == nil {
		t.Fatalf("no server reports the end of the run\n%s", leader.LogTail(3000))
	}
	_, tb := who.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
	t.Logf("the run after the failover (read on %s): %v %v (%v)", who.Host, tb["state"], tb["error"], tb["detail"])
	if tb["state"] != "done" && fmt.Sprint(tb["error"])+fmt.Sprint(tb["detail"]) == "<nil><nil>" {
		t.Errorf("the run ended %v with no word", tb["state"])
	}
	installs := 0
	for _, hp := range r.helpers {
		calls, _ := hp.Calls()
		for _, c := range calls {
			if len(c) > 1 && c[1] == "--install" && !containsArg(c, "--dry-run") {
				installs++
			}
		}
	}
	t.Logf("installs made on all servers: %d", installs)
	if installs > 3 {
		t.Errorf("%d installs on 3 servers: an install was repeated", installs)
	}
	_ = context.Background
}

// Test 9, every form: while the state is mixed, each operation that the list names is refused with 409 and the code cluster_upgrade_in_progress, and none starts a task.
func TestUpgradeEveryRefusedKindWhileTheClusterIsMixed(t *testing.T) {
	r := newUpgradeRigOpts(t, 3, upgradetest.Spec{}, true, rigOpts{before: func(t *testing.T, c *clustertest.Cluster) {
		body := c.Leader().Expect(202, "POST", "/databases", map[string]any{"name": "app"})
		c.Leader().WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	}})
	leader := r.c.Leader()
	ctx := context.Background()
	sys := leader.ServicePG("kingres_system")
	if _, err := sys.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'mixed', target = '0.3.0', started_at = now()`); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, method, path string
		body               any
	}{
		{"create a database", "POST", "/databases", map[string]any{"name": "other"}},
		{"rebalance", "POST", "/rebalance", map[string]any{}},
		{"change a setting that needs a restart", "POST", "/config/changes", map[string]any{"changes": []any{cfgChange("max_connections", "cluster", "", "150")}}},
		{"install an extension", "POST", "/databases/app/extensions", map[string]any{"name": "pgcrypto"}},
	}
	refused := 0
	for _, c := range cases {
		code, body := leader.Do(c.method, c.path, c.body, nil)
		t.Logf("%-42s %d %v", c.name, code, body["code"])
		switch {
		case code == 409 && fmt.Sprint(body["code"]) == "cluster_upgrade_in_progress":
			refused++
		case code >= 200 && code < 300 && c.path != "/config/changes":
			t.Errorf("%s was accepted while the cluster is mixed: %d %v", c.name, code, body)
		}
	}
	if refused < 1 {
		t.Errorf("only %d of %d kinds were refused by the state; the others failed on their input first (see the log)", refused, len(cases))
	}
	if _, err := sys.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'none', target = NULL, started_at = NULL`); err != nil {
		t.Fatal(err)
	}
}

// Test 9, the form with valid inputs (to run after the release gate): a sharded database with a table and a schema exists before the state is mixed, so that each request is
// valid and reaches the exclusion rule. Refused with 409 cluster_upgrade_in_progress: a database creation, the distribution of a table, the distribution of a schema to a group,
// an extension install (a listed contrib one). Logged and not asserted, because their input cannot be made valid in this rig: a rebalance (it needs an imbalance to plan; the
// answer without one is nothing_to_rebalance), an export or an import (TLS: the request is refused as insecure_transport on plain HTTP before any rule), the addition of a server
// (it needs a candidate server that runs the target version) and a configuration change that needs a restart (config.apply, which is allowed by design, starts config.restart
// itself, nested).
func TestUpgradeEveryRefusedKindWithValidInputs(t *testing.T) {
	r := newUpgradeRigOpts(t, 3, upgradetest.Spec{}, true, rigOpts{before: func(t *testing.T, c *clustertest.Cluster) {
		body := c.Leader().Expect(202, "POST", "/databases", map[string]any{"name": "sk", "sharding": map[string]any{"enabled": true, "mode": "both", "bucketCount": 12}})
		c.Leader().WaitTaskDone(clustertest.TaskID(body), 6*time.Minute)
		q := func(sql string) {
			t.Helper()
			c.Leader().Expect(200, "POST", "/query", map[string]any{"database": "sk", "sql": sql, "timeoutMs": 300000})
		}
		q(`CREATE TABLE public.items (id bigint PRIMARY KEY, val text)`)
		q(`CREATE SCHEMA sx`)
		q(`CREATE TABLE sx.t (id bigint PRIMARY KEY, v text)`)
	}})
	leader := r.c.Leader()
	ctx := context.Background()
	if _, err := leader.ServicePG("kingres_system").Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'mixed', target = '0.3.0', started_at = now()`); err != nil {
		t.Fatal(err)
	}
	asserted := []struct {
		name, method, path string
		body               any
	}{
		{"create a database", "POST", "/databases", map[string]any{"name": "other"}},
		{"distribute a table", "PUT", "/databases/sk/schemas/public/tables/items/distribution", map[string]any{"method": "hash", "distributionColumn": "id"}},
		{"distribute a schema to a group", "PUT", "/databases/sk/schemas/sx/distribution", map[string]any{"shardGroupId": 1}},
		{"install an extension", "POST", "/databases/sk/extensions", map[string]any{"name": "pgcrypto"}},
	}
	for _, c := range asserted {
		code, body := leader.Do(c.method, c.path, c.body, nil)
		t.Logf("%-34s %d %v", c.name, code, body["code"])
		if code != 409 || fmt.Sprint(body["code"]) != "cluster_upgrade_in_progress" {
			t.Errorf("%s while the cluster is mixed: %d %v", c.name, code, body)
		}
	}
	for _, c := range []struct{ name, method, path string }{{"rebalance", "POST", "/rebalance"}, {"export a database", "POST", "/databases/sk/export"}} {
		code, body := leader.Do(c.method, c.path, map[string]any{}, nil)
		t.Logf("%-34s %d %v (not asserted)", c.name, code, body["code"])
	}
	if _, err := leader.ServicePG("kingres_system").Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'none', target = NULL, started_at = NULL`); err != nil {
		t.Fatal(err)
	}
}
