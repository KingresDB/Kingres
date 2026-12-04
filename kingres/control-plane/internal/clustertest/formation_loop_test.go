// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// TestFormationOnly forms three servers with the settings of the failover and WAL-move tests (lease 12 s, standbys, a monitor every 3 s) and ends. It is
// the unit of a loop that looks for an intermittent failure of the formation itself (scripts/run-walmove-docker.sh runs it again and again with
// --evidence); a run that passes costs about one and a half minutes.
func TestFormationOnly(t *testing.T) {
	if !clustertest.Available() {
		t.Skip("KINGRESD_BIN and KINGRES_PG_BIN are not set; skipping the multi-server test")
	}
	port := pgtest.FreePort(t)
	t.Cleanup(func() { pgtest.ReleasePorts(port) })
	c := clustertest.FormEach(t, 3, func(n *clustertest.Node) []string {
		return append([]string{"-client-listen", fmt.Sprintf("%s:%d", n.Host, port), "-lease-duration", "12s", "-lease-renew", "2s", "-lease-margin", "3s"}, standbyArgs...)
	}, nil)
	for _, nd := range c.Nodes {
		if !nd.Login(clustertest.AdminUser, clustertest.AdminPass) {
			t.Fatalf("the administrator cannot sign in on node %d\n%s", nd.Index, c.Dump())
		}
	}
}
