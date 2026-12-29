// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// A database-level value is written on the primaries, wherever they are. After a switchover instance 1 of the old server
// is a standby: the change must not fail on it, the server with no primary has nothing to do, and the new primary gets
// the value. A value that a primary lost is put back by the leader's loop.
func TestConfigDatabaseValueAfterASwitchover(t *testing.T) {
	c, _, _ := foClusterWith(t, "-lease-duration", "12s", "-lease-renew", "2s", "-lease-margin", "3s")
	leader := c.Leader()
	g, old, nw := foVictim(t, c)
	waitFacts(t, leader, g)
	port := 0
	for _, s := range topology(t, leader)[g] {
		if s.server == nw.Host {
			port = s.port
		}
	}
	st, resp := leader.DoThroughRestart("POST", "/servers/"+old.Host+"/failover", map[string]any{"mode": "graceful", "shardGroupIds": []int{g},
		"targets": []map[string]any{{"shardGroupId": g, "serverId": nw.Host}}}, nil)
	if st != 202 {
		t.Fatalf("switchover request: %d %v\n%s", st, resp, leader.LogTail(3000))
	}
	if body := foWaitTask(t, leader, clustertest.TaskID(resp), 8*time.Minute, "done", "failed"); body["state"] != "done" {
		t.Fatalf("the switchover ended %v: %v", body["state"], body["error"])
	}

	// The case is the one where the old primary is back as a standby, in instance 1 of its server.
	until(t, 4*time.Minute, "the old primary to be a running standby", func() bool {
		for _, s := range topology(t, leader)[g] {
			if s.server == old.Host && s.state == "running" {
				return true
			}
		}
		return false
	})

	// onNewPrimary reads work_mem of a new session of fo on the new primary of the group.
	onNewPrimary := func() string {
		conn, err := tryStandbyConn(nw, g, port, "fo")
		if err != nil {
			return ""
		}
		defer func() { _ = conn.Close(context.Background()) }()
		var recovery bool
		var v string
		if err := conn.QueryRow(context.Background(), `SELECT pg_is_in_recovery(), current_setting('work_mem')`).Scan(&recovery, &v); err != nil || recovery {
			return ""
		}
		return v
	}
	before := ""
	until(t, 2*time.Minute, "the new primary to answer", func() bool { before = onNewPrimary(); return before != "" })

	b := cfgApply(t, leader, cfgChange("work_mem", "database", "fo", "7MB"))
	if b["state"] != "done" {
		t.Fatalf("the change after the switchover ended %v: %v", b["state"], b["error"])
	}
	until(t, time.Minute, "the new primary to have the value", func() bool { return onNewPrimary() == "7MB" })
	until(t, 2*time.Minute, "the change to be ready", func() bool {
		return leader.Expect(200, "GET", "/config/readiness?taskId="+fmt.Sprint(b["id"]), nil)["result"] == "ready"
	})

	// A primary that lost the value (as one whose server was away when it was set) gets it back.
	conn, err := tryStandbyConn(nw, g, port, "fo")
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(context.Background(), "ALTER DATABASE fo RESET work_mem")
	_ = conn.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	until(t, 3*time.Minute, "the value to be put back", func() bool { return onNewPrimary() == "7MB" })

	cfgApplyDone(t, leader, cfgChange("work_mem", "database", "fo", nil))
	until(t, time.Minute, "the new primary to be without the value", func() bool { return onNewPrimary() == before })
}
