// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// A switchover between the plan and the run is found by the check of the servers, before the clients are held or anything is stopped.
func TestAClusterRestoreStopsBeforeAnythingWhenAPrimaryRanElsewhereAtThePoint(t *testing.T) {
	f := newRIFixture(t)
	ctx := context.Background()
	f.fill()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.sys.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO kingres_cp.backup_restore_point (name, taken_at, trigger, nodes, state, actor) VALUES ('rp1', now() - interval '1 hour', 'manual', '[{"nodeId":7,"groupId":1}]', 'taken', 'alice')`)
	var id int64
	if err := f.sys.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, progress, created_by) VALUES ('server.failover', 'done', 'server', 'z', '{}', '{}', 'test') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO kingres_cp.failover_run (task_id, kind, trigger) VALUES ($1, 'failover', 'manual')`, id)
	exec(`INSERT INTO kingres_cp.failover_group (task_id, group_id, seq, old_server, new_server, started_at, promoted_at) VALUES ($1, 1, 0, 'z', 'a', now(), now())`, id)
	h := &clusterHooks{}
	tk, restoreID := f.startCluster(h)
	if tk.State != task.Failed || tk.Mark == MarkCommitted || tk.Error == nil || !strings.Contains(tk.Error.Message, "shard group 1 ran on z and runs on a") {
		t.Fatalf("%s %+v mark %q", tk.State, tk.Error, tk.Mark)
	}
	for _, c := range h.calls {
		if c == "hold" {
			t.Fatalf("the clients were held: %v", h.calls)
		}
	}
	if _, ok, _ := restorestate.ReadMarker(f.dataDir); ok {
		t.Fatal("the marker stayed")
	}
	data, _ := f.in.Manager.DataDir(1)
	if _, err := os.Stat(data + ".restore-" + itoa(restoreID)); err == nil {
		t.Fatal("a directory was restored")
	}
}
