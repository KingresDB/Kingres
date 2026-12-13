// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// Found on the 0.4.0 image: two servers added one right after the other, without waiting for the first task, each ended up trusted by the others
// through one peer only, the standbys were never created and the failover readiness was empty. The server.add tasks take turns now (membership/addgate.go).
// The test forms one server, adds the second and the third without waiting, and checks that the access file of every instance trusts all three servers, that a standby of
// every group streams, and that the topology reports the failover readiness of every group with a candidate.
func TestTwoServersAddedWithoutWaitingTrustEachOtherAndFormStandbys(t *testing.T) {
	port := pgtest.FreePort(t)
	t.Cleanup(func() { pgtest.ReleasePorts(port) })
	c := clustertest.New(t, 3)
	for _, nd := range c.Nodes {
		nd.Extra = append([]string{"-client-listen", fmt.Sprintf("%s:%d", nd.Host, port), "-lease-duration", "6s", "-lease-renew", "1s", "-lease-margin", "2s"}, standbyArgs...)
		nd.Start()
	}
	tokens := make([]string, len(c.Nodes))
	for i, nd := range c.Nodes {
		tokens[i] = nd.SetupToken()
	}
	leader := c.Leader()
	leader.InitCluster("multi")
	var ids []any
	for i := 1; i < 3; i++ {
		st, body := leader.AddServer(c.Nodes[i], tokens[i], "")
		if st != http.StatusAccepted {
			t.Fatalf("add server %d: %d %v\n%s", i, st, body, c.Dump())
		}
		ids = append(ids, clustertest.TaskID(body))
	}
	for _, id := range ids {
		leader.WaitTaskDone(id, 10*time.Minute)
	}
	for i, nd := range c.Nodes {
		if !nd.Login(clustertest.AdminUser, clustertest.AdminPass) {
			t.Fatalf("the administrator cannot sign in on node %d\n%s", i, c.Dump())
		}
	}
	// Every instance trusts every server (the access file has a rule for the address of each).
	for _, n := range c.Nodes {
		hba := hbaOf(t, n)
		for _, peer := range c.Nodes {
			if !strings.Contains(hba, peer.Host+"/32") {
				t.Errorf("node %d does not trust server %d (%s); its access file:\n%s", n.Index, peer.Index, peer.Host, hba)
			}
		}
	}
	waitStandbysOf(t, c, 3, 1, 8*time.Minute)
	// The readiness of every group is reported, with a candidate and no blocker.
	until(t, 2*time.Minute, "the failover readiness of every group in the topology", func() bool {
		st, body := leader.Do("GET", "/replication/topology", nil, nil)
		if st != 200 {
			return false
		}
		groups, _ := body["groups"].([]any)
		if len(groups) < 3 {
			return false
		}
		for _, g := range groups {
			f, _ := g.(map[string]any)["failover"].(map[string]any)
			if f == nil || f["candidateServerId"] == nil {
				return false
			}
			if b, _ := f["blockers"].([]any); len(b) != 0 {
				return false
			}
			t.Logf("group %v: possible=%v candidate=%v verdict=%v", g.(map[string]any)["id"], f["possible"], f["candidateServerId"], f["dataLossVerdict"])
		}
		return true
	})
}
