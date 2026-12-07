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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/gather"
)

// A server whose home instance became a standby (the group it served was switched over) keeps its alerts in its local alert
// store (ADR 0065): the monitor of that server finds a fault, the alert is listed through REST from every
// server with the server's id and a cluster-wide id, it is acknowledged through another server, and it is resolved when the
// fault goes. The log says once that the system database is a standby, and never reports a failed update of the alerts.
func TestAlertsOfAServerWhoseHomeInstanceIsAStandby(t *testing.T) {
	c, port, pool := foClusterWith(t, "-lease-duration", "12s", "-lease-renew", "2s", "-lease-margin", "3s", "-monitor-interval", "500ms")
	leader := c.Leader()
	g, old, nw := foVictim(t, c)
	waitFacts(t, leader, g)
	e := swEnv{c, port, pool, leader, g, old, nw, nil}
	swWait(t, e, swRequest(t, leader, old, nw, g), 8*time.Minute)

	// The home instance of the old primary's server is a standby of the new primary now, so its system database refuses writes.
	until(t, 8*time.Minute, "the home instance of the old server to be a standby in recovery", func() bool {
		for _, s := range topology(t, leader)[g] {
			if s.server != old.Host || s.state == "" || s.state == "rebuilding" {
				continue
			}
			// Not old.ServicePG: that one fails the test at once when the instance is down for a moment (it is restarted as a standby), and this wait is made for that moment.
			pw, err := os.ReadFile(filepath.Join(old.DataDir, "service-credentials"))
			if err != nil {
				return false
			}
			cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			conn, err := old.PG(cctx, "kingresd", strings.TrimSpace(string(pw)), "kingres_system")
			if err != nil {
				return false
			}
			var rec bool
			err = conn.QueryRow(cctx, "SELECT pg_is_in_recovery()").Scan(&rec)
			_ = conn.Close(context.Background())
			return err == nil && rec
		}
		return false
	})

	// A fault the monitor of that server sees: its data disk reads 96 percent full.
	old.SetFaults(fault.Spec{MonitorDiskUsedPercent: 96})
	var found map[string]any
	find := func(n *clustertest.Node, state string) map[string]any {
		for _, a := range items(t, n.Expect(200, "GET", "/alerts?state="+state+"&limit=200", nil)) {
			if a["kind"] == "diskSpaceLow" && a["serverId"] == old.Host {
				return a
			}
		}
		return nil
	}
	until(t, 2*time.Minute, "the alert diskSpaceLow of the old server through the leader", func() bool {
		found = find(leader, "open")
		return found != nil
	})
	if found["severity"] != "critical" || found["title"] != "Disk space low" || found["state"] != "open" {
		t.Errorf("the alert: %v", found)
	}
	id := int64(found["id"].(float64))
	if ord, local := gather.SplitAlertID(id); ord == 0 || local < 1<<31 {
		t.Errorf("the alert id %d is not the id of a local-store alert of a server (ordinal %d, local %d)", id, ord, local)
	}
	// The same alert, from every server's listing, once.
	for _, n := range c.Nodes {
		until(t, time.Minute, "the alert in the listing of "+n.Host, func() bool { return find(n, "open") != nil })
		count := 0
		for _, a := range items(t, n.Expect(200, "GET", "/alerts?state=open&limit=200", nil)) {
			if a["kind"] == "diskSpaceLow" && a["serverId"] == old.Host {
				count++
			}
		}
		if count != 1 {
			t.Errorf("%d open diskSpaceLow alerts of the old server in the listing of %s, want 1", count, n.Host)
		}
	}
	if _, err := os.Stat(filepath.Join(old.DataDir, "alerts-local.json")); err != nil {
		t.Errorf("the local store file of the old server: %v", err)
	}

	// It is acknowledged through another server (forwarded to the one that holds it).
	ack := leader.Expect(200, "PUT", fmt.Sprintf("/alerts/%d/acknowledgement", id), nil)
	if ack["state"] != "acknowledged" || ack["acknowledgedBy"] != clustertest.AdminUser || int64(ack["id"].(float64)) != id {
		t.Errorf("acknowledgement: %v", ack)
	}
	if a := find(nw, "acknowledged"); a == nil || a["acknowledgedBy"] != clustertest.AdminUser {
		t.Errorf("the acknowledged alert through %s: %v", nw.Host, a)
	}

	// The fault goes: the alert is resolved, and the resolved alert is listed.
	old.Heal()
	until(t, 2*time.Minute, "the alert to be resolved", func() bool {
		return find(leader, "resolved") != nil && find(leader, "open") == nil && find(leader, "acknowledged") == nil
	})
	if r := find(leader, "resolved"); r == nil || r["resolvedAt"] == nil || r["acknowledgedBy"] != clustertest.AdminUser {
		t.Errorf("the resolved alert: %v", r)
	}

	// The log of the old server: said once that the database is a standby and the alerts are kept locally; no failed update.
	log := old.Log()
	if n := strings.Count(log, "its alerts are kept in the local alert store"); n != 1 {
		t.Errorf("the old server logged the local store %d times, want 1", n)
	}
	if strings.Contains(log, `msg="updating alerts"`) || strings.Contains(log, `"msg":"updating alerts"`) {
		t.Errorf("the old server logged a failed update of the alerts:\n%s", old.LogTail(3000))
	}
}
