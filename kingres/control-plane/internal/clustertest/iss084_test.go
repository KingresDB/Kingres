// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Issue 84: sharding was switched on for a database of a cluster that has standbys (by 0.4.1 and older code, which made the catalog of the database on the
// server that took the request only), and no failover of the groups whose primary is not on that server could be planned: "The primary of shard group N is
// not in the catalog of database wallet". The leader's catalog reconcile registers the primaries that the system catalog has and the database lacks.

// catalogPrimaries reads "group host:port" of the primaries in the catalog of db, as node n holds it.
func catalogPrimaries(t *testing.T, n *clustertest.Node, db string) []string {
	t.Helper()
	ctx := context.Background()
	c := n.ServicePG(db)
	defer func() { _ = c.Close(ctx) }()
	rows, err := c.Query(ctx, `SELECT group_id, host, port FROM kingres.node WHERE role = 'primary' ORDER BY group_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var g, p int
		var h string
		if err := rows.Scan(&g, &h, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d %s:%d", g, h, p))
	}
	sort.Strings(out)
	return out
}

func catalogStandbyCount(t *testing.T, n *clustertest.Node, db string) string {
	t.Helper()
	return psScalar(t, n, db, `SELECT count(*) FROM kingres.node WHERE role = 'standby'`)
}

// switchOnLikeBefore05 does what UpdateDatabase did before 0.5.0: the extension and the catalog of the database on the server that took the request only.
func switchOnLikeBefore05(t *testing.T, leader *clustertest.Node, db string) {
	t.Helper()
	psExec(t, leader, db, `CREATE EXTENSION IF NOT EXISTS kingres_shard SCHEMA pg_catalog`)
	psExec(t, leader, db, fmt.Sprintf(`SELECT kingres.init_cluster('%s', %d)`, leader.Host, leader.PGPort))
	psExec(t, leader, "kingres_system", fmt.Sprintf(`UPDATE kingres_cp.database_setting SET sharding_enabled = true, bucket_count = 128 WHERE database_name = '%s'`, db))
}

func TestIssue84ShardingOnADatabaseKeepsFailoverPossible(t *testing.T) {
	c := clustertest.FormWithExtra(t, 3, standbyArgs, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "wallet"})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	waitStandbys(t, c, 1)
	leader := c.Leader()
	switchOnLikeBefore05(t, leader, "wallet")
	t.Logf("catalog of wallet right after the old-style switch: %v", catalogPrimaries(t, leader, "wallet"))

	sys := catalogPrimaries(t, leader, "kingres_system")
	t.Logf("system catalog primaries: %v", sys)
	until(t, 2*time.Minute, "every primary of the system catalog in the catalog of wallet", func() bool {
		return strings.Join(catalogPrimaries(t, leader, "wallet"), ",") == strings.Join(sys, ",")
	})
	until(t, 4*time.Minute, "every standby in the catalog of wallet", func() bool {
		return catalogStandbyCount(t, leader, "wallet") == "3"
	})
	// every server holds the same catalog
	for _, n := range c.Nodes {
		if got := catalogPrimaries(t, n, "wallet"); strings.Join(got, ",") != strings.Join(sys, ",") {
			t.Errorf("catalog of wallet on node %d: %v, want %v", n.Index, got, sys)
		}
	}
	// the failover of a server that is not the leader can be planned: no blocker
	victim := c.Nodes[2]
	st, plan := leader.Do("POST", "/servers/"+victim.Host+"/failover", map[string]any{"mode": "hard", "dryRun": true}, nil)
	if st != 200 || plan["blockers"] != nil && len(plan["blockers"].([]any)) > 0 {
		t.Errorf("the plan of a hard failover of %s: %d %v", victim.Host, st, plan)
	}
}

// Switching sharding on through the API registers every primary of the cluster in the catalog of the database at once, under the group ids of the system
// catalog, and the failover of any server can be planned.
func TestIssue84SwitchOnRegistersEveryPrimary(t *testing.T) {
	c := clustertest.FormWithExtra(t, 3, standbyArgs, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "wallet"})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	waitStandbys(t, c, 1)
	leader := c.Leader()
	leader.Expect(200, "PATCH", "/databases/wallet", map[string]any{"sharding": map[string]any{"enabled": true}})
	sys := catalogPrimaries(t, leader, "kingres_system")
	if got := catalogPrimaries(t, leader, "wallet"); strings.Join(got, ",") != strings.Join(sys, ",") {
		t.Fatalf("catalog of wallet right after the switch: %v, want %v", got, sys)
	}
	until(t, 3*time.Minute, "every standby in the catalog of wallet", func() bool { return catalogStandbyCount(t, leader, "wallet") == "3" })
	st, plan := leader.Do("POST", "/servers/"+c.Nodes[2].Host+"/failover", map[string]any{"mode": "hard", "dryRun": true}, nil)
	if st != 200 || plan["blockers"] != nil && len(plan["blockers"].([]any)) > 0 {
		t.Errorf("the plan of a hard failover: %d %v", st, plan)
	}
}
