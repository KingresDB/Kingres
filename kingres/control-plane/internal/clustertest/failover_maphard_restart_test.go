// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"testing"
	"time"
)

// The old leader of a hard failover of the map group has its kingresd restarted at once (as a rolling upgrade does it): the old primary is rebuilt as a standby of
// the new primary all the same, and its hold ends. Nothing may wait for a task or a mark whose owner is gone.
func TestHardFailoverOfTheMapGroupThenTheOldLeaderRestartsAtOnce(t *testing.T) {
	c, _, _, leader, nw, w := mapSwitchoverEnv(t)
	id := mapHardRequest(t, leader, nw, true)
	leader.Stop()
	time.Sleep(2 * time.Second)
	leader.Start()
	mapHardDone(t, leader, nw, id)
	if acked := w.Stop(); len(acked) == 0 {
		t.Error("the writers acknowledged no row")
	}
	deadline := time.Now().Add(8 * time.Minute)
	for {
		ok := false
		for _, v := range topology(t, nw)[0] {
			if v.server == leader.Host && v.syncState != "" && v.state == "running" {
				ok = true
			}
		}
		if ok {
			return
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(3 * time.Second)
	}
	_, fs := leader.Do("GET", "/failover", nil, nil)
	t.Logf("failover status on the old leader: %v", fs)
	_, fs = nw.Do("GET", "/failover", nil, nil)
	t.Logf("failover status on the new leader: %v", fs)
	t.Logf("old leader log: %s", quietLog(leader.LogTail(60000)))
	t.Logf("new leader log: %s", quietLog(nw.LogTail(60000)))
	for _, n := range c.Nodes {
		n.DumpGoroutines()
	}
	t.Fatal(fmt.Sprintf("the old leader %s did not return as a standby of %s within 8 minutes", leader.Host, nw.Host))
}
