// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

// The cluster tests of the upgrade of a cluster from the console (phase 19; design/cluster-upgrade-phase19-cluster-tests.md). The servers are real kingresd processes
// with real instances; the helper of each server is the test binary of the real helper code with a stand-in package manager (KINGRES_UPGRADE_STUB, built by
// run-integration.ps1); the release is a synthetic one signed with a key made for the run.

type upgradeRig struct {
	c       *clustertest.Cluster
	rel     *upgradetest.Release
	helpers map[string]*upgradetest.Helper // by server id
	major   int
}

// newUpgradeRig forms a cluster of n servers with a test helper on each, and puts a synthetic release 0.3.0 in the store of the leader, with its record and the key that signed
// it (the fixture writes the record and the key: the fetch and the upload are tested on their own).
func newUpgradeRig(t *testing.T, n int, spec upgradetest.Spec) *upgradeRig {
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
	c := clustertest.Form(t, n)
	r := &upgradeRig{c: c, helpers: map[string]*upgradetest.Helper{}}
	var ver int
	if err := c.Leader().ServicePG("postgres").QueryRow(context.Background(), "SELECT current_setting('server_version_num')::int / 10000").Scan(&ver); err != nil {
		t.Fatal(err)
	}
	r.major = ver
	spec.Major, spec.MinFrom = ver, "0.1.0"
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
	st := &upgradestore.Store{Root: filepath.Join(c.Leader().DataDir, "upgrade", "releases")}
	if err := r.rel.PutInStore(st); err != nil {
		t.Fatal(err)
	}
	sys := c.Leader().ServicePG("kingres_system")
	ctx := context.Background()
	if _, err := sys.Exec(ctx, `INSERT INTO kingres_cp.upgrade_key (fingerprint, key_string, endorsed, state, added_by) VALUES ($1, $2, true, 'trusted', 'cluster test')`, r.rel.Fingerprint, r.rel.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := sys.Exec(ctx, `INSERT INTO kingres_cp.upgrade_release (version, source, stored, verified, signed_by) VALUES ($1, 'upload', true, true, $2)`, r.rel.Spec.Version, r.rel.Fingerprint); err != nil {
		t.Fatal(err)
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
