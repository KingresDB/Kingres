// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"crypto/x509"
	"fmt"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Issue 73. A group is handed to its standby before backup is switched on: the promoted instance never archived its timeline history file. After the
// switch-on, the restart (which must restart every instance, the promoted one included) and the first full backup, a restore to a restore point can be planned.
func TestBackupSwitchedOnAfterASwitchoverCanPlanAClusterRestore(t *testing.T) {
	var g int
	var promoted *clustertest.Node
	e := bkClusterWith(t, func(c *clustertest.Cluster, leader *clustertest.Node, port int, pool *x509.CertPool) {
		var old, nw *clustertest.Node
		g, old, nw = foVictim(t, c)
		promoted = nw
		waitFacts(t, leader, g)
		id := swRequest(t, leader, old, nw, g)
		leader.WaitTaskDone(id, 10*time.Minute)
	})
	t.Logf("group %d was switched over to %s before backup was enabled", g, promoted.Host)
	// bkClusterWith took the restart; nothing may be left that waits for one
	st, body := e.leader.DoThroughRestart("POST", "/config/restarts", map[string]any{"acknowledgeDowntime": true}, nil)
	if st != 409 {
		t.Fatalf("a second restart must find nothing pending (409 nothing_pending): %d %v", st, body)
	}
	bkRun(t, e, "full")
	pid, name := bkPoint(t, e)
	plan := bkPlan(t, e.leader, map[string]any{"kind": "cluster", "target": map[string]any{"type": "restorePoint", "restorePointId": pid}, "repositoryId": e.repo})
	if plan["restorePoint"] != name {
		t.Fatalf("the plan names %v, want %s", plan["restorePoint"], name)
	}
	a := e.leader.Expect(200, "GET", "/backup/archive", nil)
	t.Logf("%s", fmt.Sprint(a))
}
