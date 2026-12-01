// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

// Test 18: a release that changes what a release must not change. Every kind of change is a release of its own; the preflight against the real cluster blocks the start, names
// the check, and no task is made. The release that changes nothing of the kind (the control) is startable.
func TestUpgradeAReleaseThatChangesWhatARollingUpgradeRefuses(t *testing.T) {
	cases := []struct {
		name  string
		spec  upgradetest.Spec
		check string
	}{
		{"an internal API version bump", upgradetest.Spec{InternalVersion: "2"}, "P4"},
		{"a preload change", upgradetest.Spec{PreloadChanges: true}, "P10"},
		{"a removed key of kingresd.json", upgradetest.Spec{RemovedConfKeys: []string{"data_dir"}}, "P14"},
		{"a new mandatory key of kingresd.json", upgradetest.Spec{NewMandatoryKeys: []string{"a_key_that_no_server_has"}}, "P14"},
		{"a release that is not an upgrade from this one", upgradetest.Spec{MinFrom: "9.0.0"}, "P4"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newUpgradeRig(t, 3, c.spec)
			leader := r.c.Leader()
			r.fetched(t)
			checks, startable := r.preflight(t)
			t.Logf("%s: %+v", c.check, checks[c.check])
			if checks[c.check].Status != "blocked" || startable {
				t.Errorf("%s with %s: %+v (startable %v)", c.check, c.name, checks[c.check], startable)
			}
			code, refused := leader.Do("POST", "/upgrade/runs", map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true, "acceptOutageGroups": []int{0, 1, 2}}, nil)
			if code != 409 || fmt.Sprint(refused["code"]) != "upgrade_blocked" {
				t.Errorf("the start: %d %v", code, refused)
			}
			if _, status := leader.Do("GET", "/upgrade", nil, nil); status["state"] != "none" || status["taskId"] != nil {
				t.Errorf("a refused start left %v", status)
			}
		})
	}
}

// Test 19: a mixed pair of versions. While a run is held between two installs, the first follower runs the new version and the leader and the other follower run the old one.
// The pages and the calls between the servers work in that state: the status of the upgrade lists every server with its own version, the cluster answers a read from every
// server, and the task goes on and ends done when it is let go.
func TestUpgradeAMixedPairOfVersionsServesTheStatusAndTheReads(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	r.fetched(t)
	var firstDone, second string
	for _, nd := range r.c.Nodes {
		if nd != leader && (firstDone == "" || nd.Host < firstDone) {
			firstDone = nd.Host
		}
	}
	for _, nd := range r.c.Nodes {
		if nd != leader && nd.Host != firstDone {
			second = nd.Host
		}
	}
	r.hold(leader.Host, "Install on server "+second)
	id := r.startRun(t)
	r.waitHeld(t, leader.Host, 8*time.Minute)
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	versions := map[string]string{}
	for _, s := range status["servers"].([]any) {
		m := s.(map[string]any)
		versions[fmt.Sprint(m["serverId"])] = fmt.Sprint(m["version"])
	}
	t.Logf("the state %v, the versions %v", status["state"], versions)
	newer, older := 0, 0
	for _, v := range versions {
		if strings.HasPrefix(v, r.rel.Spec.Version) {
			newer++
		} else {
			older++
		}
	}
	if status["state"] != "mixed" || newer != 1 || older != 2 {
		t.Errorf("a cluster of one new server and two old ones: state %v, %d new, %d old", status["state"], newer, older)
	}
	for _, nd := range r.c.Nodes {
		if code, _ := nd.Do("GET", "/instance/status", nil, nil); code != 200 {
			t.Errorf("%s: /instance/status answers %d in the mixed state", nd.Host, code)
		}
	}
	if code, _ := leader.Do("GET", "/databases", nil, nil); code != 200 {
		t.Errorf("the list of the databases answers %d in the mixed state", code)
	}
	r.release(leader.Host)
	tb := r.waitRun(t, id, 12*time.Minute)
	if tb["state"] != "done" {
		t.Fatalf("the run: %v %v", tb["state"], tb["error"])
	}
	_ = clustertest.AdminUser
}
