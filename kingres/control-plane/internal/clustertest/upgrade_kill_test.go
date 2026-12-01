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
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

// hold makes the run wait at the named step on the server that runs it (the step hook of the build of the cluster tests); waitHeld waits until a step is held and returns its
// name; release lets it go on.
func (r *upgradeRig) hold(host, step string) {
	if err := os.WriteFile(filepath.Join(os.Getenv("KINGRES_TEST_UPGRADE_SOCKET_DIR"), host+".hold"), []byte(step), 0o600); err != nil {
		panic(err)
	}
}

func (r *upgradeRig) release(host string) {
	dir := os.Getenv("KINGRES_TEST_UPGRADE_SOCKET_DIR")
	_ = os.Remove(filepath.Join(dir, host+".hold"))
	_ = os.Remove(filepath.Join(dir, host+".at"))
}

func (r *upgradeRig) waitHeld(t *testing.T, host string, d time.Duration) string {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		r.pump(t, r.rel.Spec.Version, map[string]bool{})
		if b, err := os.ReadFile(filepath.Join(os.Getenv("KINGRES_TEST_UPGRADE_SOCKET_DIR"), host+".at")); err == nil && len(b) > 0 {
			return string(b)
		}
	}
	t.Fatalf("no step was held on %s in %s\n%s", host, d, r.c.Leader().LogTail(3000))
	return ""
}

func (r *upgradeRig) startRun(t *testing.T) any {
	t.Helper()
	body := r.c.Leader().Expect(202, "POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true, "acceptOutageGroups": []int{0, 1, 2}})
	return clustertest.TaskID(body)
}

func (r *upgradeRig) fetched(t *testing.T) {
	t.Helper()
	l := r.c.Leader()
	body := l.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	l.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
}

// Tests 4 and 6 in their kill form: the kingresd of the leader is killed (SIGKILL) just before its own install step, comes back, and the run goes on from that step and ends
// done, with the leader last and every server on the target.
func TestUpgradeTheLeaderIsKilledBeforeItsOwnInstallAndTheRunResumes(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	r.fetched(t)
	r.hold(leader.Host, clusterupgrade.StepInstall+leader.Host)
	id := r.startRun(t)
	if got := r.waitHeld(t, leader.Host, 6*time.Minute); got != clusterupgrade.StepInstall+leader.Host {
		t.Fatalf("held at %q", got)
	}
	leader.Kill()
	r.release(leader.Host)
	leader.Start()
	if !leader.Login(clustertest.AdminUser, clustertest.AdminPass) {
		t.Fatal("no sign in after the restart")
	}
	tb := r.waitRun(t, id, 12*time.Minute)
	t.Logf("after the kill and the restart: %v %v (%v)", tb["state"], tb["error"], tb["detail"])
	// the engine may pause a task that its server left behind; the pause says what to do, and a resume goes on from the step
	for i := 0; i < 3 && tb["state"] == "paused"; i++ {
		leader.Expect(200, "POST", fmt.Sprintf("/upgrade/runs/%v/resume", id), nil)
		tb = r.waitRun(t, id, 12*time.Minute)
		t.Logf("after a resume: %v %v (%v)", tb["state"], tb["error"], tb["detail"])
	}
	if tb["state"] != "done" {
		t.Fatalf("the run is %v: %v\n%s", tb["state"], tb["error"], leader.LogTail(4000))
	}
	order := installOrder(tb)
	t.Logf("the installs: %v", order)
	if len(order) != 3 || order[2] != leader.Host {
		t.Errorf("the leader was not last: %v", order)
	}
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	if status["state"] != "none" {
		t.Errorf("the state: %v", status["state"])
	}
}

// Test 12: a follower dies at its own install and does not come back at once. The run does not end done and names the server; the state is mixed (the servers installed before it
// hold the target); a console call that declares the cluster consistent is refused while a server that answers is below the target; when the server returns, a new run to the
// same target finishes.
func TestUpgradeAServerThatDiesAtItsInstallStopsTheRunAndTheNextRunFinishes(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	r.fetched(t)
	var followers []*clustertest.Node
	for _, nd := range r.c.Nodes {
		if nd != leader {
			followers = append(followers, nd)
		}
	}
	sort.Slice(followers, func(i, j int) bool { return followers[i].Host < followers[j].Host })
	victim := followers[1]
	r.hold(leader.Host, clusterupgrade.StepInstall+victim.Host)
	id := r.startRun(t)
	r.waitHeld(t, leader.Host, 6*time.Minute)
	victim.Kill()
	r.release(leader.Host)
	tb := r.waitRun(t, id, 10*time.Minute)
	t.Logf("with %s dead: %v %v", victim.Host, tb["state"], tb["error"])
	if tb["state"] == "done" || !strings.Contains(fmt.Sprint(tb["error"])+fmt.Sprint(tb["detail"]), victim.Host) {
		t.Errorf("the run with a dead server: %v %v", tb["state"], tb["error"])
	}
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	if status["state"] != "mixed" {
		t.Errorf("the state: %v", status["state"])
	}
	code, body := leader.Do("POST", "/upgrade/state/clear", map[string]any{"force": true, "confirm": r.rel.Spec.Version, "servers": []string{victim.Host}}, nil)
	t.Logf("declaring the cluster consistent with %s left out: %d %v", victim.Host, code, body["code"])
	if code == 200 || code == 202 {
		t.Errorf("the cluster was declared consistent while %s is below the target", leader.Host)
	}
	victim.Start()
	if !victim.Login(clustertest.AdminUser, clustertest.AdminPass) {
		t.Fatal("no sign in on the returned server")
	}
	id = r.startRun(t)
	tb = r.waitRun(t, id, 12*time.Minute)
	t.Logf("the next run: %v %v", tb["state"], tb["error"])
	if tb["state"] != "done" {
		t.Fatalf("the next run is %v: %v\n%s", tb["state"], tb["error"], leader.LogTail(4000))
	}
	if _, status = leader.Do("GET", "/upgrade", nil, nil); status["state"] != "none" {
		t.Errorf("the state after the next run: %v", status["state"])
	}
}

// extensionUpdate gives the extension a new default version with an update path from the installed one, in the private PostgreSQL install of the test (a copy that no other run
// uses; the control file is put back when the test ends). With failing the update script raises an error; the returned function makes the script work.
func extensionUpdate(t *testing.T, ext string, failing bool) (newVersion string, apply, fix func()) {
	t.Helper()
	pgbin := os.Getenv("KINGRES_PG_BIN")
	if pgbin == "" {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	dir := filepath.Join(filepath.Dir(pgbin), "share", "postgresql", "extension")
	control := filepath.Join(dir, ext+".control")
	orig, err := os.ReadFile(control)
	if err != nil {
		t.Skipf("no control file of %s: %v", ext, err)
	}
	var old string
	for _, l := range strings.Split(string(orig), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "default_version"); ok {
			old = strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "=")), "'")
		}
	}
	if old == "" {
		t.Fatalf("no default_version in %s", control)
	}
	newVersion = old + "-t"
	script := filepath.Join(dir, fmt.Sprintf("%s--%s--%s.sql", ext, old, newVersion))
	body := "SELECT 1;\n"
	if failing {
		body = "DO $$ BEGIN RAISE EXCEPTION 'the update script of the test fails'; END $$;\n"
	}
	t.Cleanup(func() { _ = os.Remove(script); _ = os.WriteFile(control, orig, 0o644) })
	changed := strings.Replace(string(orig), "'"+old+"'", "'"+newVersion+"'", 1)
	if changed == string(orig) {
		t.Fatalf("the control file of %s does not name its version in quotes", ext)
	}
	apply = func() {
		if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(control, []byte(changed), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return newVersion, apply, func() { _ = os.WriteFile(script, []byte("SELECT 1;\n"), 0o644) }
}

// Test 14: an extension update that fails. The release has a new version of kingres_shard with an update path whose script fails: the preflight passes (the path exists), the run
// reaches the step of the extensions after every server was installed, the step fails and says which extension, and the state stays mixed. With the script mended, a resume or
// a new run of the same target ends it.
func TestUpgradeAnExtensionUpdateThatFailsStopsAtTheStepAndSaysWhich(t *testing.T) {
	t.Skip("PENDING FIXTURE: a user database (the only place the extension step updates) makes P6 block (check_cluster() cannot run in a database that is not sharded) and, when sharded, its groups need synchronous standbys that this rig does not have; the next round builds the rig with standbys")
	ver, apply, fix := extensionUpdate(t, "kingres_shard", true)
	r := newUpgradeRig(t, 3, upgradetest.Spec{Extensions: map[string]string{"kingres_shard": ver}})
	bodyDB := r.c.Leader().Expect(202, "POST", "/databases", map[string]any{"name": "app"})
	r.c.Leader().WaitTaskDone(clustertest.TaskID(bodyDB), 4*time.Minute)
	if _, err := r.c.Leader().ServicePG("app").Exec(context.Background(), `CREATE EXTENSION kingres_shard`); err != nil {
		t.Fatal(err)
	}
	apply() // after the cluster was made: its own set-up installs the extension at the default version
	leader := r.c.Leader()
	r.fetched(t)
	if checks, _ := r.preflight(t); checks["P7"].Status == "blocked" {
		t.Fatalf("P7 with an update path: %+v", checks["P7"])
	}
	id := r.startRun(t)
	tb := r.waitRun(t, id, 12*time.Minute)
	t.Logf("with a failing update script: %v %v (%v)", tb["state"], tb["error"], tb["detail"])
	if tb["state"] == "done" {
		t.Fatalf("the run ended done with a failing update script")
	}
	if !strings.Contains(fmt.Sprint(tb["error"])+fmt.Sprint(tb["detail"]), "kingres_shard") {
		t.Errorf("the failure does not name the extension: %v", tb["error"])
	}
	steps := stepStatesByName(tb)
	t.Logf("steps: install of the leader %v, extensions %q", steps["Install on server "+leader.Host], steps[clusterupgrade.StepExtensions])
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	t.Logf("the state: %v", status["state"])
	fix()
	if tb["state"] == "paused" {
		leader.Expect(200, "POST", fmt.Sprintf("/upgrade/runs/%v/resume", id), nil)
		tb = r.waitRun(t, id, 8*time.Minute)
	} else {
		code, body := leader.Do("POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true, "acceptOutageGroups": []int{0, 1, 2}}, nil)
		t.Logf("a new run to the same target after the script was mended: %d %v %v", code, body["code"], body["detail"])
		if code == 202 {
			tb = r.waitRun(t, clustertest.TaskID(body), 8*time.Minute)
		}
	}
	t.Logf("after the script was mended: %v %v", tb["state"], tb["error"])
	if tb["state"] != "done" {
		t.Errorf("the extension step cannot be finished after the script was mended: %v %v", tb["state"], tb["error"])
	}
}

// Test 16: the routing settings while a run is in progress. The run is held after the routing settings were switched off; a bulk INSERT ... SELECT into a distributed table is
// refused, a single row with a constant key is not; when the run ends the bulk insert works again.
func TestUpgradeBulkWritesAreRefusedWhileTheRoutingSettingsAreOff(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	ctx := context.Background()
	r.fetched(t)
	db := leader.ServicePG("kingres_system")
	if _, err := db.Exec(ctx, `CREATE TABLE items (id bigint PRIMARY KEY, v text)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `SELECT kingres.create_distributed_table('items', 'id')`); err != nil {
		t.Fatal(err)
	}
	first := r.c.Nodes[1].Host
	r.hold(leader.Host, clusterupgrade.StepInstall+first)
	id := r.startRun(t)
	r.waitHeld(t, leader.Host, 6*time.Minute)
	_, bulkErr := db.Exec(ctx, `INSERT INTO items SELECT g, 'x' FROM generate_series(1, 100) g`)
	_, oneErr := db.Exec(ctx, `INSERT INTO items VALUES (1000, 'one')`)
	t.Logf("while the settings are off: bulk: %v; single row: %v", bulkErr, oneErr)
	r.release(leader.Host)
	if bulkErr == nil {
		t.Errorf("a bulk INSERT ... SELECT into a distributed table was accepted while the routing settings are off")
	}
	if oneErr != nil {
		t.Errorf("a single row with a constant key was refused: %v", oneErr)
	}
	tb := r.waitRun(t, id, 12*time.Minute)
	if tb["state"] != "done" {
		t.Fatalf("the run: %v %v", tb["state"], tb["error"])
	}
	if _, err := leader.ServicePG("kingres_system").Exec(ctx, `INSERT INTO items SELECT g, 'x' FROM generate_series(2, 100) g`); err != nil {
		t.Errorf("the bulk insert after the run: %v", err)
	}
}
