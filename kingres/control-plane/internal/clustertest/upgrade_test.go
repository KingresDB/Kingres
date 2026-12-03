// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

// The cluster tests of the upgrade of a cluster from the console (phase 19; design/cluster-upgrade-phase19-cluster-tests.md). The servers are real kingresd processes
// with real instances; the helper of each server is the test binary of the real helper code with a stand-in package manager (KINGRES_UPGRADE_STUB, built by
// run-integration.ps1); the release is a synthetic one signed with a key made for the run.

type upgradeRig struct {
	c            *clustertest.Cluster
	rel          *upgradetest.Release
	helpers      map[string]*upgradetest.Helper // by server id
	major        int
	restarted    map[string]bool // the servers that were restarted as the target, for the whole test
	loginMayFail bool            // a test that fails the leader over: the old leader may not accept a sign in after its restart
}

// newUpgradeRig forms a cluster of n servers with a test helper on each, and puts a synthetic release 0.3.0 in the store of the leader, with its record and the key that signed
// it (the fixture writes the record and the key: the fetch and the upload are tested on their own).
func newUpgradeRig(t *testing.T, n int, spec upgradetest.Spec) *upgradeRig {
	return newUpgradeRigWith(t, n, spec, true)
}

// newUpgradeRigWith is newUpgradeRig that puts the release in the store and its record in the repository only when withRelease says so (the upload test brings it through the
// REST operations); the key that signed it is trusted in both cases.
func newUpgradeRigWith(t *testing.T, n int, spec upgradetest.Spec, withRelease bool) *upgradeRig {
	return newUpgradeRigOpts(t, n, spec, withRelease, rigOpts{})
}

// rigOpts are the options of a rig that most tests do not need: standbys gives every group a synchronous streaming standby (the cluster of the tests of the failovers); before runs
// on the leader after the cluster is made and before the release is built (a test makes its databases there); ext maps an extension to the version that the release has of it
// (merged over the versions that are installed in any database).
type rigOpts struct {
	standbys bool
	before   func(t *testing.T, c *clustertest.Cluster)
	ext      map[string]string
}

func newUpgradeRigOpts(t *testing.T, n int, spec upgradetest.Spec, withRelease bool, o rigOpts) *upgradeRig {
	t.Helper()
	stub := os.Getenv("KINGRES_UPGRADE_STUB")
	if !clustertest.Available() {
		t.Skip("KINGRESD_BIN and KINGRES_PG_BIN are not set; skipping the multi-server test")
	}
	if stub == "" {
		t.Fatal("KINGRES_UPGRADE_STUB (the test binary of the upgrade helper) is not set: run-integration.ps1 builds it")
	}
	sockDir, err := os.MkdirTemp(os.Getenv("KINGRES_TEST_ROOT"), "up")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KINGRES_TEST_UPGRADE_SOCKET_DIR", sockDir)
	var c *clustertest.Cluster
	if o.standbys {
		c = clustertest.FormWithExtra(t, n, standbyArgs, nil)
		waitStandbys(t, c, 1)
	} else {
		c = clustertest.Form(t, n)
	}
	if o.before != nil {
		o.before(t, c)
	}
	r := &upgradeRig{c: c, helpers: map[string]*upgradetest.Helper{}}
	var ver int
	if err := c.Leader().ServicePG("postgres").QueryRow(context.Background(), "SELECT current_setting('server_version_num')::int / 10000").Scan(&ver); err != nil {
		t.Fatal(err)
	}
	r.major = ver
	spec.Major = ver
	if spec.MinFrom == "" {
		spec.MinFrom = "0.1.0"
	}
	// the release is one that this tree can run: the schema version of its system database is the one that the binary migrates to, and the extensions are at the versions that
	// the cluster has now (the update path of the extensions is covered by the unit tests; a run over a release that changes none leaves them as they are)
	if spec.SysdbVersion == 0 {
		ms, err := sysdb.Embedded()
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range ms {
			spec.SysdbVersion = max(spec.SysdbVersion, m.Version)
		}
	}
	if spec.Extensions == nil {
		spec.Extensions = map[string]string{}
		dbs := []string{"kingres_system"}
		drows, err := c.Leader().ServicePG("postgres").Query(context.Background(), `SELECT datname::text FROM pg_database WHERE datallowconn AND NOT datistemplate AND datname NOT IN ('postgres', 'kingres_system')`)
		if err != nil {
			t.Fatal(err)
		}
		for drows.Next() {
			var d string
			if err := drows.Scan(&d); err != nil {
				t.Fatal(err)
			}
			dbs = append(dbs, d)
		}
		drows.Close()
		for _, d := range dbs {
			rows, err := c.Leader().ServicePG(d).Query(context.Background(), `SELECT extname::text, extversion::text FROM pg_extension WHERE extname LIKE 'kingres_%'`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var n, v string
				if err := rows.Scan(&n, &v); err != nil {
					t.Fatal(err)
				}
				spec.Extensions[n] = v
			}
			rows.Close()
		}
		for k, v := range o.ext {
			spec.Extensions[k] = v
		}
	}
	if r.rel, err = upgradetest.NewRelease(spec); err != nil {
		t.Fatal(err)
	}
	for _, nd := range c.Nodes {
		h, err := upgradetest.StartHelper(stub, filepath.Join(sockDir, "h"+fmt.Sprint(nd.Index)), upgradetest.HelperOptions{
			Socket: filepath.Join(sockDir, nd.Host+".sock"), Release: r.rel,
			Installed: []upgradetest.Installed{{Name: "kingres", Version: fmt.Sprintf("0.1.0+pg%d-1", ver)}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(h.Stop)
		r.helpers[nd.Host] = h
	}
	// the leader's store, the record of the release and the key that the control plane trusts
	if withRelease {
		st := &upgradestore.Store{Root: filepath.Join(c.Leader().DataDir, "upgrade", "releases")}
		if err := r.rel.PutInStore(st); err != nil {
			t.Fatal(err)
		}
	}
	sys := c.Leader().ServicePG("kingres_system")
	ctx := context.Background()
	if _, err := sys.Exec(ctx, `INSERT INTO kingres_cp.upgrade_key (fingerprint, key_string, endorsed, state, added_by) VALUES ($1, $2, true, 'trusted', 'cluster test')`, r.rel.Fingerprint, r.rel.Key); err != nil {
		t.Fatal(err)
	}
	if withRelease {
		if _, err := sys.Exec(ctx, `INSERT INTO kingres_cp.upgrade_release (version, source, stored, verified, signed_by) VALUES ($1, 'upload', true, true, $2)`, r.rel.Spec.Version, r.rel.Fingerprint); err != nil {
			t.Fatal(err)
		}
	}
	if o.standbys {
		// streaming is not yet in sync: the groups commit synchronously only when the standby is in sync (P6)
		for end := time.Now().Add(4 * time.Minute); time.Now().Before(end); time.Sleep(2 * time.Second) {
			_, body := c.Leader().Do("POST", "/upgrade/preflight", map[string]any{"version": r.rel.Spec.Version}, nil)
			blocked := false
			checks, _ := body["checks"].([]any)
			for _, raw := range checks {
				if m, _ := raw.(map[string]any); m["id"] == "P6" && m["status"] == "blocked" {
					blocked = true
				}
			}
			if !blocked {
				break
			}
		}
	}
	return r
}

type check struct{ ID, Status, Reason string }

func (r *upgradeRig) preflight(t *testing.T) (checks map[string]check, startable bool) {
	t.Helper()
	body := r.c.Leader().Expect(200, "POST", "/upgrade/preflight", map[string]any{"version": r.rel.Spec.Version})
	checks = map[string]check{}
	for _, raw := range body["checks"].([]any) {
		m := raw.(map[string]any)
		ck := check{ID: m["id"].(string), Status: m["status"].(string), Reason: fmt.Sprint(m["reason"])}
		checks[ck.ID] = ck
		t.Logf("%s %-8s %s", ck.ID, ck.Status, ck.Reason)
	}
	return checks, body["startable"] == true
}

// Test 2 of the list: the preflight against a real cluster. Every fact comes from the real thing: the records of the leader, the databases through the service connection,
// the instance state of every server over the internal API, the helper of every server over the real socket and descriptor wire, the files of the release that the fetch sent
// over the mutual TLS. Nothing is Unread (no check P0), the checks that a healthy cluster passes pass, and a server whose instances were stopped on purpose is named.
func TestUpgradePreflightAgainstARealCluster(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	// before the fetch the servers other than the leader have no files: P3 says so
	checks, _ := r.preflight(t)
	if _, p0 := checks["P0"]; p0 {
		t.Fatalf("a normal cluster has a check P0: %+v", checks["P0"])
	}
	if checks["P3"].Status != "blocked" || !strings.Contains(checks["P3"].Reason, "not on the server yet") {
		t.Errorf("P3 before the fetch: %+v", checks["P3"])
	}
	// a server that has received nothing has room: its store is on a volume that is read before the directory exists
	if checks["P8"].Status == "blocked" && strings.Contains(checks["P8"].Reason, "0 bytes free") {
		t.Errorf("P8 before the fetch reads no space: %+v", checks["P8"])
	}
	// the fetch sends each server its files and has its helper verify them
	body := leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	task := leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	t.Logf("fetch task: %v", task["state"])
	for _, h := range r.helpers {
		calls, _ := h.Calls()
		if len(calls) == 0 {
			t.Error("a helper was not asked for anything by the fetch")
		}
	}
	checks, startable := r.preflight(t)
	if _, p0 := checks["P0"]; p0 {
		t.Fatalf("a normal cluster has a check P0: %+v", checks["P0"])
	}
	for _, id := range []string{"P1", "P2", "P3", "P4", "P5", "P6", "P7", "P8", "P10", "P12", "P13", "P14"} {
		if checks[id].Status == "blocked" {
			t.Errorf("%s is blocked on a healthy cluster: %s", id, checks[id].Reason)
		}
	}
	t.Logf("startable: %v", startable)
	// the groups come from the sharding catalog: this cluster has no standby, so every group is an outage that the start must accept, and P9 names them
	if checks["P9"].Status != "warning" || !strings.Contains(checks["P9"].Reason, "have no synchronous standby") {
		t.Errorf("P9 on a cluster without standbys: %+v", checks["P9"])
	}
	// a server whose instances were stopped on purpose is named by P1 (the instance state of another server is read over GET /instance/status)
	r.c.Nodes[2].StopInstance()
	checks, startable = r.preflight(t)
	if checks["P1"].Status != "blocked" || !strings.Contains(checks["P1"].Reason, r.c.Nodes[2].Host) || startable {
		t.Errorf("P1 with a server whose instances are stopped: %+v (startable %v)", checks["P1"], startable)
	}
}

// Test 9, one case: the restore of the primaries from the Upgrade page goes through the failover service (the restore is wired); a cluster whose groups are all on their
// preferred servers has nothing to restore, which the service says as the failover service does.
func TestUpgradeRestoreOfThePrimariesIsWired(t *testing.T) {
	r := newUpgradeRig(t, 2, upgradetest.Spec{})
	code, body := r.c.Leader().Do("POST", "/upgrade/state/restore-primaries", nil, nil)
	t.Logf("restore: %d %v", code, body)
	if code == 422 && strings.Contains(fmt.Sprint(body["code"]), "unsupported_operation") {
		t.Fatalf("the restore is not wired: %v", body)
	}
	if code != 422 && code != 202 && code != 409 {
		t.Errorf("status %d: %v", code, body)
	}
}

// stepStates returns the state of each step of a task by name.
func stepStatesByName(body map[string]any) map[string]string {
	out := map[string]string{}
	prog, _ := body["progress"].(map[string]any)
	steps, _ := prog["steps"].([]any)
	for _, s := range steps {
		m, _ := s.(map[string]any)
		out[fmt.Sprint(m["name"])] = fmt.Sprint(m["state"])
	}
	return out
}

// routingValues reads the value of a setting on every server through the configuration API.
func routingValues(t *testing.T, n *clustertest.Node, name string) map[string]string {
	t.Helper()
	body := n.Expect(200, "GET", "/config/parameters/"+name, nil)
	out := map[string]string{}
	servers, _ := body["servers"].([]any)
	for _, s := range servers {
		m, _ := s.(map[string]any)
		out[fmt.Sprint(m["serverId"])] = fmt.Sprint(m["value"])
	}
	return out
}

// Test 8 in its first form, which also settles "the configuration push as a nested task" and "the restore as a nested task": a run is started, passes the preflight, the
// verify of every server and the restore point, switches the routing settings off through config.apply (a task of its own, nested in the step), and then waits in the install
// of the first server (the stand-in package manager is made slow, so the state is still none and nothing is installed). The settings are off on every server. The run is
// cancelled: the hook of the failed run puts the settings back through config.apply again, and the record is gone.
func TestUpgradeCancelBeforeTheFirstInstallPutsTheRoutingSettingsBack(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	body := leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	const setting = "kingres_shard.enable_routing"
	before := routingValues(t, leader, setting)
	t.Logf("before: %v", before)
	for _, v := range before {
		if v != "on" {
			t.Fatalf("the routing setting is not on at the start: %v", before)
		}
	}
	started := time.Now()
	body = leader.Expect(202, "POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true,
		"acceptOutageGroups": []int{0, 1, 2}, "acceptVisibilityGap": false})
	id := clustertest.TaskID(body)
	// the first server of the run is the first that is not the leader; its package manager becomes slow once the restore point is taken
	first := r.c.Nodes[1].Host
	var slowed bool
	deadline := time.Now().Add(4 * time.Minute)
	var steps map[string]string
	for time.Now().Before(deadline) {
		_, tb := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
		steps = stepStatesByName(tb)
		if tb["state"] == "failed" || tb["state"] == "done" {
			t.Fatalf("the run ended early: %v %v", tb["state"], tb["error"])
		}
		if !slowed && steps["Take a restore point"] == "done" {
			if err := r.helpers[first].SetRules(upgradetest.Rule{Match: "dpkg-query", Mode: "slow", DelayMS: 120000}); err != nil {
				t.Fatal(err)
			}
			slowed = true
		}
		if steps["Switch the routing settings off"] == "done" {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if steps["Switch the routing settings off"] != "done" {
		t.Fatalf("the routing step did not end: %v\n%s", steps, leader.LogTail(4000))
	}
	t.Logf("the routing settings were switched off %s after the start; steps %v", time.Since(started).Round(time.Second), steps)
	off := routingValues(t, leader, setting)
	for h, v := range off {
		if v != "off" {
			t.Errorf("server %s: the setting is %q after the step, want off", h, v)
		}
	}
	if st, _ := leader.Do("GET", "/upgrade", nil, nil); st != 200 {
		t.Errorf("status %d", st)
	}
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	if status["state"] != "none" {
		t.Errorf("the state before the first install is %v, want none", status["state"])
	}
	leader.Expect(200, "POST", fmt.Sprintf("/upgrade/runs/%v/cancel", id), map[string]any{"confirm": r.rel.Spec.Version})
	var after map[string]string
	for end := time.Now().Add(4 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		after = routingValues(t, leader, setting)
		ok := len(after) == len(before)
		for _, v := range after {
			ok = ok && v == "on"
		}
		if ok {
			t.Logf("the settings are back after the cancel: %v", after)
			return
		}
	}
	t.Fatalf("the routing settings were not put back after the cancel: %v\n%s", after, leader.LogTail(4000))
}

// Test 10: the helper of one server refuses the set (a dependency that is not met: the dry run of the package manager fails). The run does not install anything anywhere: it
// stops at the verify of that server, which is before the restore point and the routing settings, so the state is none and the settings are as they were. An administrator who
// fixes the server resumes; one who does not cancels, and the cancel leaves the cluster as it was.
func TestUpgradeAHelperThatRefusesStopsTheRunBeforeAnythingChanges(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	body := leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	bad := r.c.Nodes[2].Host
	if err := r.helpers[bad].SetRules(upgradetest.Rule{Match: "--dry-run", Mode: "fail", Output: "dpkg: dependency problems prevent configuration of kingres:\n kingres depends on libmissing"}); err != nil {
		t.Fatal(err)
	}
	// the preflight sees it too: the dry run of that server fails (P3)
	checks, startable := r.preflight(t)
	if checks["P3"].Status != "blocked" || !strings.Contains(checks["P3"].Reason, bad) || startable {
		t.Errorf("P3 with a helper that refuses: %+v (startable %v)", checks["P3"], startable)
	}
	// the start is refused with the reason, before a task exists
	code, refused := leader.Do("POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true,
		"acceptOutageGroups": []int{0, 1, 2}}, nil)
	t.Logf("start: %d %v", code, refused["detail"])
	if code != 409 || fmt.Sprint(refused["code"]) != "upgrade_blocked" {
		t.Errorf("the start was not refused as blocked: %d %v", code, refused)
	}
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	if status["state"] != "none" || status["taskId"] != nil {
		t.Errorf("a refused start left %v", status)
	}
	for h, v := range routingValues(t, leader, "kingres_shard.enable_routing") {
		if v != "on" {
			t.Errorf("server %s: the setting is %q", h, v)
		}
	}
	// no install was made on any server
	for h, hp := range r.helpers {
		calls, _ := hp.Calls()
		for _, c := range calls {
			if len(c) > 1 && c[1] == "--install" && !containsArg(c, "--dry-run") {
				t.Errorf("server %s: an install was made: %v", h, c)
			}
		}
	}
}

func containsArg(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// upload sends one file of the release through the REST operations (create, one chunk, which is the last: the files are small), and returns the status of the last answer.
func upload(t *testing.T, n *clustertest.Node, name string, data []byte) {
	t.Helper()
	body := n.Expect(201, "POST", "/upgrade/uploads", map[string]any{"fileName": name, "sizeBytes": len(data)})
	id := fmt.Sprint(body["uploadId"])
	st, resp, _ := n.DoBytes("PATCH", "/upgrade/uploads/"+id, data, map[string]string{"Upload-Offset": "0", "Content-Type": "application/octet-stream", "Content-Length": fmt.Sprint(len(data))})
	if st != 200 && st != 201 && st != 204 {
		t.Fatalf("the chunk of %s: %d %v", name, st, resp)
	}
}

// Test 3: the release comes through the upload of the console, in the order that the design requires (the sums, their signed note, then the files that they list), and the fetch
// sends every server its own files and has its helper check them. A file that the signed sums do not list, a file with another hash and a note that no trusted key signed are
// refused before anything is kept.
func TestUpgradeUploadThenFetchGivesEveryServerItsFiles(t *testing.T) {
	r := newUpgradeRigWith(t, 3, upgradetest.Spec{}, false)
	leader := r.c.Leader()
	// out of order: a package before the sums
	main := r.rel.Set["deb-amd64"][0]
	code, body := leader.Do("POST", "/upgrade/uploads", map[string]any{"fileName": main, "sizeBytes": len(r.rel.Files[main])}, nil)
	if code != 409 {
		t.Errorf("a package before the sums: %d %v", code, body)
	}
	upload(t, leader, upgradetest.SumsName, r.rel.Files[upgradetest.SumsName])
	// a note that no trusted key signed is refused and the upload is deleted
	other, _ := upgradetest.NewRelease(upgradetest.Spec{})
	body = leader.Expect(201, "POST", "/upgrade/uploads", map[string]any{"fileName": upgradetest.NoteName, "sizeBytes": len(other.Files[upgradetest.NoteName])})
	code, resp, _ := leader.DoBytes("PATCH", "/upgrade/uploads/"+fmt.Sprint(body["uploadId"]), other.Files[upgradetest.NoteName],
		map[string]string{"Upload-Offset": "0", "Content-Type": "application/octet-stream", "Content-Length": fmt.Sprint(len(other.Files[upgradetest.NoteName]))})
	if code < 400 {
		t.Errorf("a note of another key was accepted: %d %v", code, resp)
	}
	upload(t, leader, upgradetest.NoteName, r.rel.Files[upgradetest.NoteName])
	// a file with another hash than the signed sums list
	bad := append([]byte(nil), r.rel.Files[main]...)
	bad[0] ^= 0xff
	body = leader.Expect(201, "POST", "/upgrade/uploads", map[string]any{"fileName": main, "sizeBytes": len(bad)})
	code, resp, _ = leader.DoBytes("PATCH", "/upgrade/uploads/"+fmt.Sprint(body["uploadId"]), bad,
		map[string]string{"Upload-Offset": "0", "Content-Type": "application/octet-stream", "Content-Length": fmt.Sprint(len(bad))})
	if code < 400 {
		t.Errorf("a package with another hash was accepted: %d %v", code, resp)
	}
	for _, n := range r.rel.Names() {
		if n == upgradetest.SumsName || n == upgradetest.NoteName {
			continue
		}
		upload(t, leader, n, r.rel.Files[n])
	}
	rels := leader.Expect(200, "GET", "/upgrade/releases", nil)
	items, _ := rels["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["stored"] != true || items[0].(map[string]any)["verified"] != true || items[0].(map[string]any)["source"] != "upload" {
		t.Fatalf("the release after the upload: %v", rels)
	}
	body = leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	checks, _ := r.preflight(t)
	if checks["P3"].Status != "ok" || checks["P2"].Status != "ok" {
		t.Errorf("P2 %+v P3 %+v", checks["P2"], checks["P3"])
	}
	// every server has the files in its own store
	for _, nd := range r.c.Nodes {
		dir := filepath.Join(nd.DataDir, "upgrade", "releases", fmt.Sprintf("%s-pg%d", r.rel.Spec.Version, r.major))
		for _, n := range []string{main, upgradetest.SumsName, upgradetest.NoteName} {
			if b, err := os.ReadFile(filepath.Join(dir, n)); err != nil || len(b) != len(r.rel.Files[n]) {
				t.Errorf("server %s: %s: %v", nd.Host, n, err)
			}
		}
	}
}

// Test 9, the first form: while the state of the cluster is mixed the tasks that the design refuses are refused with cluster_upgrade_in_progress (KX010 against the real
// task table), the state says so, and clearing it by hand is refused while the servers are not at the target and while a server that answers is named as left out.
func TestUpgradeTheMixedStateExcludesAndIsNotClearedByHand(t *testing.T) {
	r := newUpgradeRig(t, 2, upgradetest.Spec{})
	leader := r.c.Leader()
	sys := leader.ServicePG("kingres_system")
	ctx := context.Background()
	if _, err := sys.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'mixed', target = '0.3.0', started_at = now()`); err != nil {
		t.Fatal(err)
	}
	code, body := leader.Do("POST", "/databases", map[string]any{"name": "excluded"}, nil)
	t.Logf("database.create while mixed: %d %v", code, body["code"])
	if code != 409 || fmt.Sprint(body["code"]) != "cluster_upgrade_in_progress" {
		t.Errorf("a database was created while the cluster is mixed: %d %v", code, body)
	}
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	if status["state"] != "mixed" || status["targetVersion"] != "0.3.0" {
		t.Errorf("the state: %v", status)
	}
	code, body = leader.Do("POST", "/upgrade/state/clear", map[string]any{}, nil)
	if code != 409 || fmt.Sprint(body["code"]) != "upgrade_not_consistent" {
		t.Errorf("the state was cleared by hand with servers below the target: %d %v", code, body)
	}
	code, body = leader.Do("POST", "/upgrade/state/clear", map[string]any{"force": true, "confirm": "0.3.0", "servers": []string{r.c.Nodes[1].Host}}, nil)
	if code != 409 {
		t.Errorf("a server that answers was left out: %d %v", code, body)
	}
	// a second run to another target is refused by the state; the same target is not
	code, body = leader.Do("POST", "/upgrade/runs", map[string]any{"version": "0.4.0", "confirm": "0.4.0", "confirmBackup": true}, nil)
	if code == 202 || code == 200 {
		t.Errorf("a run to another target started while the cluster is mixed: %d %v", code, body)
	}
	if _, err := sys.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'none', target = NULL, started_at = NULL`); err != nil {
		t.Fatal(err)
	}
	if code, body = leader.Do("POST", "/databases", map[string]any{"name": "allowed"}, nil); code != 202 {
		t.Errorf("a database was refused after the state was cleared: %d %v", code, body)
	}
}

// Test 7, the first form: a pause that is asked for is taken at a step boundary ("paused at the request of an administrator"), nothing is installed, and a paused run that is
// cancelled leaves the cluster as it was.
func TestUpgradePauseAtAStepBoundaryAndCancelWhilePaused(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	body := leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	body = leader.Expect(202, "POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true, "acceptOutageGroups": []int{0, 1, 2}})
	id := clustertest.TaskID(body)
	leader.Expect(200, "POST", fmt.Sprintf("/upgrade/runs/%v/pause", id), nil)
	var tb map[string]any
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		_, tb = leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
		if tb["state"] == "paused" || tb["state"] == "failed" || tb["state"] == "done" {
			break
		}
	}
	if tb["state"] != "paused" {
		t.Fatalf("the run is %v: %v\n%s", tb["state"], tb["error"], leader.LogTail(3000))
	}
	t.Logf("paused: %v; steps %v", tb["detail"], stepStatesByName(tb))
	if !strings.Contains(fmt.Sprint(tb["detail"]), "request of an administrator") {
		t.Errorf("the pause says %v", tb["detail"])
	}
	// resume then pause again is a request that is consumed once: a second pause call while paused is a conflict
	if code, _ := leader.Do("POST", fmt.Sprintf("/upgrade/runs/%v/pause", id), nil, nil); code != 409 {
		t.Errorf("a pause of a paused run: %d", code)
	}
	// resumeTask (contract 0.37.0) goes on only with a paused change of the preload list: for a paused upgrade it answers 422 and the run stays paused (its own request is resumeUpgrade)
	if code, rb := leader.Do("POST", fmt.Sprintf("/tasks/%v/resume", id), nil, nil); code != 422 || rb["code"] != "unsupported_operation" {
		t.Errorf("resumeTask of a paused upgrade: %d %v", code, rb)
	}
	if _, tb2 := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil); tb2["state"] != "paused" {
		t.Errorf("the upgrade is %v after resumeTask", tb2["state"])
	}
	leader.Expect(200, "POST", fmt.Sprintf("/upgrade/runs/%v/cancel", id), map[string]any{"confirm": r.rel.Spec.Version})
	for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		_, tb = leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
		if tb["state"] == "failed" || tb["state"] == "done" {
			break
		}
	}
	if tb["state"] != "failed" {
		t.Errorf("the cancelled run is %v", tb["state"])
	}
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	if status["state"] != "none" {
		t.Errorf("the state after the cancel: %v", status["state"])
	}
	for h, v := range routingValues(t, leader, "kingres_shard.enable_routing") {
		if v != "on" {
			t.Errorf("server %s: %q", h, v)
		}
	}
	for h, hp := range r.helpers {
		calls, _ := hp.Calls()
		for _, c := range calls {
			if len(c) > 1 && c[1] == "--install" && !containsArg(c, "--dry-run") {
				t.Errorf("server %s: an install was made: %v", h, c)
			}
		}
	}
}

// pump restarts, in the test goroutine, every server whose stand-in package manager has installed the target: the restart stands for the new package that replaces kingresd,
// and the server reports the target version from then on (-test-version, which only the build of the cluster tests knows). It returns how many servers it restarted.
func (r *upgradeRig) pump(t *testing.T, target string, restarted map[string]bool) int {
	if r.restarted == nil {
		r.restarted = map[string]bool{}
	}
	restarted = r.restarted
	t.Helper()
	n := 0
	for _, nd := range r.c.Nodes {
		if restarted[nd.Host] {
			continue
		}
		inst, err := r.helpers[nd.Host].Installed()
		if err != nil {
			continue
		}
		for _, p := range inst {
			if p.Name == "kingres" && strings.HasPrefix(p.Version, target+"+") {
				t.Logf("restarting %s as %s", nd.Host, target)
				nd.Stop()
				nd.Extra = append(nd.Extra, "-test-version", target)
				nd.Start()
				if !nd.Login(clustertest.AdminUser, clustertest.AdminPass) && !r.loginMayFail {
					t.Fatalf("the administrator cannot sign in to %s after the restart", nd.Host)
				}
				restarted[nd.Host] = true
				n++
			}
		}
	}
	return n
}

// waitRun waits for the run to end, restarting the servers that were upgraded, and returns the task. A leader that restarts answers nothing for a moment and has lost its
// sessions: the poll signs in again.
func (r *upgradeRig) waitRun(t *testing.T, id any, d time.Duration) map[string]any {
	t.Helper()
	leader := r.c.Leader()
	restarted := map[string]bool{}
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		r.pump(t, r.rel.Spec.Version, restarted)
		code, tb := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
		switch {
		case code == 401:
			leader.Login(clustertest.AdminUser, clustertest.AdminPass)
		case code == 200 && (tb["state"] == "done" || tb["state"] == "failed" || tb["state"] == "paused"):
			return tb
		}
	}
	_, last := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
	_, topo := leader.Do("GET", "/replication/topology", nil, nil)
	t.Logf("the topology: %v\n%s\n%s", topo, standbyLog(r.c), captureStandbys(r.c))
	leader.DumpGoroutines() // the stacks of the leader go into its log: where is it stuck
	t.Fatalf("the run did not end in %s; the task: state %v, error %v, detail %v, steps %v\n%s", d, last["state"], last["error"], last["detail"], stepStatesByName(last), leader.LogTail(4000))
	return nil
}

// Test 1: the happy run, to the end, on three servers: the preflight, the fetch, the start, a step for each server in the order of the design (the leader last: its own install
// restarts the very kingresd that runs the task), the migration of the system database, the extensions, the settings back, the final check. At the end every server reports the
// target version, the state is none, the routing settings are as they were and the store of the leader is empty.
func TestUpgradeTheHappyRunToTheEnd(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	body := leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	started := time.Now()
	body = leader.Expect(202, "POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true, "acceptOutageGroups": []int{0, 1, 2}})
	id := clustertest.TaskID(body)
	tb := r.waitRun(t, id, 12*time.Minute)
	t.Logf("the run ended %s after the start: %v %v", time.Since(started).Round(time.Second), tb["state"], tb["error"])
	if tb["state"] != "done" {
		t.Fatalf("the run is %v: %v (detail: %v; steps %v)\n%s", tb["state"], tb["error"], tb["detail"], stepStatesByName(tb), leader.LogTail(5000))
	}
	steps := stepStatesByName(tb)
	for name, st := range steps {
		if st != "done" && st != "skipped" {
			t.Errorf("step %q is %s", name, st)
		}
	}
	// the order of the installs: the leader is last
	order := installOrder(tb)
	t.Logf("the installs, in the order they finished: %v", order)
	if len(order) != 3 || order[2] != leader.Host {
		t.Errorf("the leader was not last: %v", order)
	}
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	if status["state"] != "none" {
		t.Errorf("the state after the run: %v", status["state"])
	}
	for _, s := range status["servers"].([]any) {
		m := s.(map[string]any)
		if !strings.HasPrefix(fmt.Sprint(m["version"]), r.rel.Spec.Version) {
			t.Errorf("server %v reports %v", m["serverId"], m["version"])
		}
	}
	for h, v := range routingValues(t, leader, "kingres_shard.enable_routing") {
		if v != "on" {
			t.Errorf("server %s: the routing setting is %q after the run", h, v)
		}
	}
	for _, h := range r.helpers {
		inst, _ := h.Installed()
		if len(inst) != 1 || !strings.HasPrefix(inst[0].Version, r.rel.Spec.Version+"+") {
			t.Errorf("a stand-in holds %v", inst)
		}
	}
}

// installOrder lists the servers of the steps "Install on server X" by the time each step finished.
func installOrder(tb map[string]any) []string {
	type fin struct {
		host string
		at   string
	}
	var l []fin
	prog, _ := tb["progress"].(map[string]any)
	steps, _ := prog["steps"].([]any)
	for _, s := range steps {
		m, _ := s.(map[string]any)
		name := fmt.Sprint(m["name"])
		if h, ok := strings.CutPrefix(name, "Install on server "); ok {
			l = append(l, fin{h, fmt.Sprint(m["finishedAt"])})
		}
	}
	sort.Slice(l, func(i, j int) bool { return l[i].at < l[j].at })
	var out []string
	for _, f := range l {
		out = append(out, f.host)
	}
	return out
}

// Test 2: a fault at the install step of a server. The stand-in package manager of that server fails the install: the run fails at the step of that server by its name, no server
// after it is touched, the servers before it hold the target, and the state of the cluster is not "none" when a server was upgraded (the cluster is mixed until an administrator
// resumes or clears it). The fault is made on the first server to be installed (nothing was changed before it) and on the second one (one server was changed before it).
func TestUpgradeAFaultAtTheInstallOfAServer(t *testing.T) {
	for _, pos := range []int{0, 1} {
		t.Run(fmt.Sprintf("install number %d", pos+1), func(t *testing.T) {
			r := newUpgradeRig(t, 3, upgradetest.Spec{})
			leader := r.c.Leader()
			body := leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
			leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
			// the followers are installed in the order of their addresses, the leader last
			var followers []string
			for _, nd := range r.c.Nodes {
				if nd != leader {
					followers = append(followers, nd.Host)
				}
			}
			sort.Strings(followers)
			bad := followers[pos]
			if err := r.helpers[bad].SetRules(upgradetest.Rule{Match: "--install", Not: "--dry-run", Mode: "fail", Output: "dpkg: error processing package kingres (--install): no space left on device"}); err != nil {
				t.Fatal(err)
			}
			body = leader.Expect(202, "POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true, "acceptOutageGroups": []int{0, 1, 2}})
			tb := r.waitRun(t, clustertest.TaskID(body), 8*time.Minute)
			steps := stepStatesByName(tb)
			t.Logf("the run: %v: %v", tb["state"], tb["error"])
			if tb["state"] != "failed" || !strings.Contains(fmt.Sprint(tb["error"]), bad) {
				t.Errorf("the run did not fail naming %s: %v %v", bad, tb["state"], tb["error"])
			}
			if steps["Install on server "+bad] != "failed" {
				t.Errorf("the step of %s is %q", bad, steps["Install on server "+bad])
			}
			for _, h := range append(followers[pos+1:], leader.Host) {
				if st := steps["Install on server "+h]; st == "done" || st == "running" || st == "failed" {
					t.Errorf("server %s was reached after the fault: %q", h, st)
				}
				inst, _ := r.helpers[h].Installed()
				if len(inst) != 1 || strings.HasPrefix(inst[0].Version, r.rel.Spec.Version+"+") {
					t.Errorf("server %s holds %v after the fault", h, inst)
				}
			}
			_, status := leader.Do("GET", "/upgrade", nil, nil)
			t.Logf("the state after the fault: %v", status["state"])
			if pos > 0 && status["state"] != "mixed" {
				t.Errorf("one server holds the target and the state is %v", status["state"])
			}
		})
	}
}

// Tests 13 and 20: the keys of the project. A second key that the key of the run endorsed (a statement made by the real release tool) is accepted on every server; a key
// without a statement is only recorded as pending and no helper holds it; a statement about another key is refused; the key of the run retires the second key and every
// helper then holds it as retired.
func TestUpgradeAKeyEndorsedByTheKeyOfTheRunIsAcceptedEverywhere(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	tool := os.Getenv("KINGRES_RELEASE_TOOL")
	if tool == "" {
		t.Fatal("KINGRES_RELEASE_TOOL (kingres-release-tool) is not set: run-integration.ps1 builds it")
	}
	leader := r.c.Leader()
	next, fp, _, err := upgradetest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	note, err := upgradetest.StatementWithTool(tool, "endorse", r.rel.Private, next, 30)
	if err != nil {
		t.Fatal(err)
	}
	held := func(h *upgradetest.Helper, fp string) (found, retired bool) {
		resp, err := h.Client.Status(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range resp.Keys {
			if k.Fingerprint == fp {
				return true, k.Retired
			}
		}
		return false, false
	}
	// a statement about another key is refused, and nothing is held
	other, _, _, _ := upgradetest.NewKey()
	code, body := leader.Do("POST", "/upgrade/keys", map[string]any{"key": other, "endorsement": string(note)}, nil)
	t.Logf("a statement about another key: %d %v", code, body["code"])
	if code < 400 {
		t.Errorf("a statement about another key was accepted: %d %v", code, body)
	}
	// the endorsed key
	code, body = leader.Do("POST", "/upgrade/keys", map[string]any{"key": next, "endorsement": string(note)}, nil)
	t.Logf("the endorsed key: %d %v", code, body)
	if code != 200 && code != 201 {
		t.Fatalf("the endorsed key was refused: %d %v", code, body)
	}
	for h, hp := range r.helpers {
		if f, _ := held(hp, fp); !f {
			t.Errorf("server %s does not hold the endorsed key", h)
		}
	}
	// a key with no statement waits as pending
	pend, pfp, _, _ := upgradetest.NewKey()
	code, body = leader.Do("POST", "/upgrade/keys", map[string]any{"key": pend}, nil)
	t.Logf("a key without a statement: %d %v", code, body)
	if code != 200 && code != 201 {
		t.Fatalf("a key without a statement: %d %v", code, body)
	}
	for h, hp := range r.helpers {
		if f, _ := held(hp, pfp); f {
			t.Errorf("server %s holds a key that nobody endorsed", h)
		}
	}
	// the key of the run retires the endorsed key
	ret, err := upgradetest.StatementWithTool(tool, "retire", r.rel.Private, fp, 30)
	if err != nil {
		t.Fatal(err)
	}
	code, body = leader.Do("POST", "/upgrade/keys/"+fp+"/retire", map[string]any{"statement": string(ret)}, nil)
	t.Logf("the retirement: %d %v", code, body)
	if code != 200 && code != 202 {
		t.Fatalf("the retirement was refused: %d %v", code, body)
	}
	for h, hp := range r.helpers {
		if f, rt := held(hp, fp); !f || !rt {
			t.Errorf("server %s: found %v retired %v", h, f, rt)
		}
	}
}

// A fetch from the fake GitHub (an HTTPS server with an authority of its own, which only the build of the cluster tests reaches): the leader lists the release, downloads its
// files, verifies them against the key of the run and stores them; an outage of the downloads fails the fetch with a reason and a second try works.
func TestUpgradeFetchFromTheFakeGitHub(t *testing.T) {
	r := newUpgradeRigWith(t, 3, upgradetest.Spec{}, false)
	fake, err := upgradetest.NewFakeGitHub(t.TempDir(), r.rel)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	t.Setenv("KINGRES_TEST_GITHUB_API", fake.URL)
	t.Setenv("KINGRES_TEST_GITHUB_CA", fake.CAFile)
	leader := r.c.Leader()
	leader.Stop()
	leader.Start()
	if !leader.Login(clustertest.AdminUser, clustertest.AdminPass) {
		t.Fatal("the administrator cannot sign in after the restart")
	}
	// the check asks GitHub which releases there are; the fetch then knows the release
	code, cb := leader.Do("POST", "/upgrade/check", map[string]any{}, nil)
	t.Logf("the check: %d %v", code, cb)
	if code == 202 {
		leader.WaitTaskDone(clustertest.TaskID(cb), 3*time.Minute)
	} else if code != 200 {
		t.Fatalf("the check: %d %v", code, cb)
	}
	fake.SetFail(503)
	body := leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	tb := leader.WaitTask(clustertest.TaskID(body), 3*time.Minute)
	t.Logf("a fetch during an outage: %v %v", tb["state"], tb["error"])
	if tb["state"] != "failed" {
		t.Errorf("the fetch during an outage is %v", tb["state"])
	}
	fake.SetFail(0)
	body = leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	_, list := leader.Do("GET", "/upgrade/releases", nil, nil)
	t.Logf("the releases: %v", list)
	if reqs := fake.Requests(); len(reqs) < 3 {
		t.Errorf("the fake saw %v", reqs)
	}
	st := &upgradestore.Store{Root: filepath.Join(leader.DataDir, "upgrade", "releases")}
	for _, n := range r.rel.Names() {
		if f, err := st.Open(r.rel.Spec.Version, r.rel.Spec.Major, n); err != nil {
			t.Errorf("the store of the leader lacks %s: %v", n, err)
		} else {
			f.Close()
		}
	}
}

// Tests 21 and 22: a run beside a bounded write load (2 MB/s, 256 MB at most, stopped with the test). The run ends done, the load went on and wrote rows before, during and after,
// and every row that was acknowledged is in the table at the end.
func TestUpgradeUnderAWriteLoad(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	ctx := context.Background()
	pg := leader.ServicePG("postgres")
	if _, err := pg.Exec(ctx, `CREATE TABLE IF NOT EXISTS upgrade_load (id bigserial PRIMARY KEY, payload text)`); err != nil {
		t.Fatal(err)
	}
	writer := leader.ServicePG("postgres") // one connection, used only by the load
	var acked atomic.Int64
	load := clustertest.StartLoad(t, func(ctx context.Context, n int) error {
		_, err := writer.Exec(ctx, `INSERT INTO upgrade_load (payload) VALUES (repeat('x', $1))`, n)
		if err == nil {
			acked.Add(1)
		}
		return err
	}, 2<<20, 256<<20)
	time.Sleep(2 * time.Second)
	before := load.Rows()
	body := leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	body = leader.Expect(202, "POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true, "acceptOutageGroups": []int{0, 1, 2}})
	tb := r.waitRun(t, clustertest.TaskID(body), 12*time.Minute)
	if tb["state"] != "done" {
		t.Fatalf("the run is %v: %v", tb["state"], tb["error"])
	}
	time.Sleep(2 * time.Second)
	load.Stop()
	t.Logf("the load: %d rows, %d failed writes (last: %q), %d rows before the run", load.Rows(), load.Errors(), load.LastError(), before)
	if before == 0 || load.Rows() <= before {
		t.Errorf("the load did not run before and after the run: %d before, %d in all", before, load.Rows())
	}
	var n int64
	if err := leader.ServicePG("postgres").QueryRow(ctx, `SELECT count(*) FROM upgrade_load`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < acked.Load() {
		t.Errorf("%d rows were acknowledged and %d are in the table", acked.Load(), n)
	}
}

// Test 8 (disk): the reserve and a full volume. A follower whose volume looks nearly full (the free-space source of the build of the cluster tests) blocks the preflight at P8
// by its name and the start is refused; with the space back the start is allowed. A helper that sees its own volume full stops the run at the install of that server or the
// preflight stops it first, by the name of the server, and nothing is installed on any server after it.
func TestUpgradeAFullVolumeBlocksTheRunByTheNameOfTheServer(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	body := leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	var follower *clustertest.Node
	for _, nd := range r.c.Nodes {
		if nd != leader {
			follower = nd
		}
	}
	if err := upgradetest.SetServerFree(follower.DataDir, 1<<20); err != nil {
		t.Fatal(err)
	}
	checks, startable := r.preflight(t)
	if checks["P8"].Status != "blocked" || !strings.Contains(checks["P8"].Reason, follower.Host) || startable {
		t.Errorf("P8 with a nearly full volume on %s: %+v (startable %v)", follower.Host, checks["P8"], startable)
	}
	code, refused := leader.Do("POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true, "acceptOutageGroups": []int{0, 1, 2}}, nil)
	if code != 409 || fmt.Sprint(refused["code"]) != "upgrade_blocked" {
		t.Errorf("the start with a full volume: %d %v", code, refused)
	}
	if err := upgradetest.ClearServerFree(follower.DataDir); err != nil {
		t.Fatal(err)
	}
	if checks, startable = r.preflight(t); checks["P8"].Status == "blocked" || !startable {
		t.Errorf("P8 with the space back: %+v (startable %v)", checks["P8"], startable)
	}
	// the helper of the follower sees its own volume full
	if err := r.helpers[follower.Host].SetFree(0); err != nil {
		t.Fatal(err)
	}
	checks, startable = r.preflight(t)
	t.Logf("the preflight with a helper that sees a full volume: startable %v, P3 %+v, P8 %+v", startable, checks["P3"], checks["P8"])
	if startable {
		body = leader.Expect(202, "POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true, "acceptOutageGroups": []int{0, 1, 2}})
		tb := r.waitRun(t, clustertest.TaskID(body), 8*time.Minute)
		t.Logf("the run: %v %v", tb["state"], tb["error"])
		if tb["state"] != "failed" || !strings.Contains(fmt.Sprint(tb["error"]), follower.Host) {
			t.Errorf("a full volume did not stop the run by the name of %s: %v %v", follower.Host, tb["state"], tb["error"])
		}
	} else if !strings.Contains(checks["P3"].Reason+checks["P8"].Reason, follower.Host) {
		t.Errorf("the preflight blocked without the name of %s", follower.Host)
	}
}

// Test 13: the key that signed the release is retired in the middle of a run. The console refuses (a key is not retired while a run goes on); a helper that was told directly
// by a second key, endorsed by the key of the run, reads its keys again: when the run is resumed the install on that server is refused and the run does not end done.
func TestUpgradeTheKeyOfTheReleaseIsRetiredInTheMiddleOfARun(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	tool := os.Getenv("KINGRES_RELEASE_TOOL")
	if tool == "" {
		t.Fatal("KINGRES_RELEASE_TOOL (kingres-release-tool) is not set: run-integration.ps1 builds it")
	}
	leader := r.c.Leader()
	body := leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	second, _, secondPriv, err := upgradetest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	endorse, err := upgradetest.StatementWithTool(tool, "endorse", r.rel.Private, second, 30)
	if err != nil {
		t.Fatal(err)
	}
	leader.Expect(201, "POST", "/upgrade/keys", map[string]any{"key": second, "endorsement": string(endorse)})
	body = leader.Expect(202, "POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true, "acceptOutageGroups": []int{0, 1, 2}})
	id := clustertest.TaskID(body)
	leader.Expect(200, "POST", fmt.Sprintf("/upgrade/runs/%v/pause", id), nil)
	var tb map[string]any
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		_, tb = leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
		if tb["state"] == "paused" || tb["state"] == "failed" || tb["state"] == "done" {
			break
		}
	}
	if tb["state"] != "paused" {
		t.Fatalf("the run is %v: %v", tb["state"], tb["error"])
	}
	retire, err := upgradetest.StatementWithTool(tool, "retire", secondPriv, r.rel.Fingerprint, 30)
	if err != nil {
		t.Fatal(err)
	}
	// the console refuses to retire a key while a run goes on; a helper that is told directly (the statement reaches it by another way) reads its keys again at the next call
	code, rb := leader.Do("POST", "/upgrade/keys/"+r.rel.Fingerprint+"/retire", map[string]any{"statement": string(retire)}, nil)
	t.Logf("the console retires the key of the run during the run: %d %v", code, rb["code"])
	if code != 409 || fmt.Sprint(rb["code"]) != "upgrade_in_progress" {
		t.Errorf("the console retired a key during a run: %d %v", code, rb)
	}
	var victim *clustertest.Node
	for _, nd := range r.c.Nodes {
		if nd != leader {
			victim = nd
		}
	}
	resp, err := r.helpers[victim.Host].Client.Do(context.Background(), helperclient.Request{Op: helperclient.OpKeyRetire, Fingerprint: r.rel.Fingerprint, Statement: retire}, nil)
	if err != nil || !resp.OK {
		t.Fatalf("the helper of %s did not retire the key: %v %+v", victim.Host, err, resp)
	}
	leader.Expect(200, "POST", fmt.Sprintf("/upgrade/runs/%v/resume", id), nil)
	tb = r.waitRun(t, id, 6*time.Minute)
	t.Logf("after the resume: %v %v", tb["state"], tb["error"])
	if !strings.Contains(fmt.Sprint(tb["error"]), victim.Host) {
		t.Errorf("the run does not name %s: %v", victim.Host, tb["error"])
	}
	if tb["state"] == "done" {
		t.Errorf("a run signed by a retired key ended done")
	}
	calls, _ := r.helpers[victim.Host].Calls()
	for _, c := range calls {
		if len(c) > 1 && c[1] == "--install" && !containsArg(c, "--dry-run") {
			t.Errorf("server %s: an install was made with a retired key: %v", victim.Host, c)
		}
	}
}
