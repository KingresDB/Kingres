// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"testing"
	"time"
)

// After a switchover the old primary's server holds only standbys (its home instance is a standby). A database made or dropped then must not wait for that
// server for ever with "cannot execute CREATE DATABASE in a read-only transaction": the change runs on the primaries and reaches the server by replication
// (0.5.1; in 0.5.0 the step of that server was refused with 25006 and tried again until it was cancelled).
func TestDatabaseCreateAndDropAfterASwitchoverLeavesAServerWithOnlyStandbys(t *testing.T) {
	c, _, _ := foClusterWith(t, "-lease-duration", "12s", "-lease-renew", "2s", "-lease-margin", "3s")
	leader := c.Leader()
	g, old, nw := foVictim(t, c)
	waitFacts(t, leader, g)
	st, resp := leader.DoThroughRestart("POST", "/servers/"+old.Host+"/failover", map[string]any{"mode": "graceful", "shardGroupIds": []int{g},
		"targets": []map[string]any{{"shardGroupId": g, "serverId": nw.Host}}}, nil)
	if st != 202 {
		t.Fatalf("switchover request: %d %v\n%s", st, resp, leader.LogTail(3000))
	}
	swWait(t, swEnv{c: c, leader: leader, g: g, old: old, nw: nw}, resp["id"], 8*time.Minute)
	if host := swPrimaryHost(t, leader, g); host != nw.Host {
		t.Fatalf("the primary of group %d is on %s, want %s", g, host, nw.Host)
	}
	body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "afterswitch"})
	leader.WaitTaskDone(body["id"], 3*time.Minute)
	body = leader.Expect(202, "DELETE", "/databases/afterswitch?confirm=afterswitch", nil)
	leader.WaitTaskDone(body["id"], 3*time.Minute)
	// the lock of the operation is free: another change of the servers is accepted at once
	body = leader.Expect(202, "POST", "/databases", map[string]any{"name": "afterswitch2"})
	leader.WaitTaskDone(body["id"], 3*time.Minute)
	// Review of 0.5.1: the extensions of the database went into the primaries (the new primary of the group runs next to a home instance that may be a standby) and not
	// into a home standby, where CREATE EXTENSION was refused with 25006; every server shows them, the standbys by replication.
	for _, n := range c.Nodes {
		until(t, 2*time.Minute, "the extensions of afterswitch2 on every server", func() bool {
			return psScalar(t, n, "afterswitch2", `SELECT count(*) FROM pg_extension WHERE extname IN ('kingres_columnar', 'kingres_timepart', 'pg_stat_statements')`) == "3"
		})
	}
}
