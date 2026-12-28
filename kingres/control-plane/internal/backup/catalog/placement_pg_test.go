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

// The placement at a restore point is read from the recorded promotions: a switchover moves it, the move back undoes it, and a run that promoted nothing does not count.
func TestPlacementReadsTheRecordedPromotions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	base := time.Now().Add(-time.Hour)
	for _, s := range []string{"s1", "s2", "s3"} {
		if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.server (server_id) VALUES ($1)`, s); err != nil {
			t.Fatal(err)
		}
	}
	run := func(group, minute int, from, to string, promoted bool) {
		t.Helper()
		var id int64
		if err := e.sys.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, progress, created_by) VALUES ('server.failover', 'done', 'server', $1, '{}', '{}', 'test') RETURNING id`, from).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.failover_run (task_id, kind, trigger) VALUES ($1, 'failover', 'manual')`, id); err != nil {
			t.Fatal(err)
		}
		at := base.Add(time.Duration(minute) * time.Minute)
		var when *time.Time
		if promoted {
			when = &at
		}
		if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.failover_group (task_id, group_id, seq, old_server, new_server, started_at, promoted_at) VALUES ($1, $2, 0, $3, $4, $5, $6)`,
			id, group, from, to, at, when); err != nil {
			t.Fatal(err)
		}
	}
	check := func(minute int, now map[int]string, want []restoreplan.MovedPrimary) {
		t.Helper()
		moved, uncertain, members, err := catalog.Placement(ctx, e.sys, catalog.RestorePoint{TakenAt: base.Add(time.Duration(minute) * time.Minute)}, []int{0, 1}, now)
		if err != nil || uncertain != nil || !reflect.DeepEqual(moved, want) || len(members) != 3 {
			t.Fatalf("point at %d: moved %v uncertain %v members %v: %v", minute, moved, uncertain, members, err)
		}
	}
	run(0, 10, "s1", "s3", true)
	run(1, 12, "s2", "s3", true)
	run(1, 14, "s3", "s1", false) // given up before the promotion
	now := map[int]string{0: "s3", 1: "s3"}
	check(5, now, []restoreplan.MovedPrimary{{Group: 0, Then: "s1", Now: "s3"}, {Group: 1, Then: "s2", Now: "s3"}})
	check(11, now, []restoreplan.MovedPrimary{{Group: 1, Then: "s2", Now: "s3"}})
	check(20, now, nil)
	run(0, 30, "s3", "s1", true)
	run(1, 31, "s3", "s2", true)
	check(5, map[int]string{0: "s1", 1: "s2"}, nil)
}
