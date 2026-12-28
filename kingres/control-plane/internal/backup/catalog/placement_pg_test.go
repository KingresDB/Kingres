// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
)

// The placement at a restore point comes from the node catalogue, and from the recorded promotions for a node that is gone: a run that promoted nothing does not count,
// and a move of the map group counts from the start of its run.
func TestPlacementReadsTheNodesAndTheRecordedPromotions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	base := time.Now().Add(-time.Hour)
	min := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	for _, s := range []string{"s1", "s2", "s3"} {
		if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.server (server_id) VALUES ($1)`, s); err != nil {
			t.Fatal(err)
		}
	}
	// a promotion that started a minute before it happened
	run := func(group, minute int, from, to string, promoted bool) {
		t.Helper()
		var id int64
		if err := e.sys.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, progress, created_by) VALUES ('server.failover', 'done', 'server', $1, '{}', '{}', 'test') RETURNING id`, from).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.failover_run (task_id, kind, trigger) VALUES ($1, 'failover', 'manual')`, id); err != nil {
			t.Fatal(err)
		}
		var when *time.Time
		if promoted {
			w := min(minute + 1)
			when = &w
		}
		if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.failover_group (task_id, group_id, seq, old_server, new_server, started_at, promoted_at) VALUES ($1, $2, 0, $3, $4, $5, $6)`,
			id, group, from, to, min(minute), when); err != nil {
			t.Fatal(err)
		}
	}
	point := []restoreplan.PointNode{{NodeID: 1, GroupID: 0}, {NodeID: 2, GroupID: 1}}
	now := map[int]string{0: "s3", 1: "s3"}
	check := func(at time.Time, want []restoreplan.MovedPrimary, unsure []int) {
		t.Helper()
		moved, uncertain, members, err := catalog.Placement(ctx, e.sys, at, point, now)
		if err != nil || !reflect.DeepEqual(uncertain, unsure) || !reflect.DeepEqual(moved, want) || len(members) != 3 {
			t.Fatalf("point at %v: moved %v uncertain %v members %v: %v", at.Sub(base), moved, uncertain, members, err)
		}
	}
	run(0, 10, "s1", "s3", true)
	run(1, 10, "s2", "s3", true)
	run(1, 14, "s3", "s1", false) // given up before the promotion
	// no node catalogue: the records alone. Between the start and the promotion, the map group counts as moved already, another group does not
	half := min(10).Add(30 * time.Second)
	check(half, []restoreplan.MovedPrimary{{Group: 1, Then: "s2", Now: "s3"}}, []int{0})
	check(min(5), []restoreplan.MovedPrimary{{Group: 0, Then: "s1", Now: "s3"}, {Group: 1, Then: "s2", Now: "s3"}}, nil)
	check(min(20), nil, []int{0, 1})
	// with the nodes of the point in the catalogue, their hosts say it
	for _, q := range []string{`CREATE SCHEMA kingres`, `CREATE TABLE kingres.node (node_id int PRIMARY KEY, group_id int NOT NULL, host text NOT NULL)`,
		`INSERT INTO kingres.node VALUES (1, 0, 's1'), (2, 1, 's2')`} {
		if _, err := e.sys.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	check(min(20), []restoreplan.MovedPrimary{{Group: 0, Then: "s1", Now: "s3"}, {Group: 1, Then: "s2", Now: "s3"}}, nil)
}
