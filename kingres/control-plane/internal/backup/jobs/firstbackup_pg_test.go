// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
)

// refusingHooks refuses the first backup, as the exclusion of the tasks does while something is in the way.
type refusingHooks struct{ RestoreHooks }

func (refusingHooks) FirstBackup(context.Context, []int, string) (int64, error) {
	return 0, errors.New("task of kind backup.run excluded by backup.restore.cluster")
}

// wantFirstBackup checks what a completed restore owes: the backup was not asked for inside the restore's task, a refused start keeps it owed, the next call starts it
// once and records it.
func (f *riFixture) wantFirstBackup(restoreID int64) {
	t, ctx := f.t, context.Background()
	t.Helper()
	read := func() (n struct {
		Task    int64 `json:"firstBackupTask"`
		Pending bool  `json:"firstBackupPending"`
	}) {
		row, err := catalog.GetRestore(ctx, f.sys, restoreID)
		if err != nil || row.State != "completed" || json.Unmarshal(row.Result, &n) != nil {
			t.Fatalf("%+v %v", row, err)
		}
		return n
	}
	note := func() bool {
		row, err := catalog.GetRestore(ctx, f.sys, restoreID)
		return err == nil && strings.Contains(string(row.Result), firstBackupAwaited)
	}
	if !note() {
		t.Fatal("the report does not say that the backup is owed")
	}
	hooks := f.tasks.Hooks
	f.tasks.Hooks = refusingHooks{hooks}
	if ids, err := f.tasks.StartFirstBackups(ctx); err == nil || len(ids) != 0 || !read().Pending {
		t.Fatalf("a refused start: %v %v %+v", ids, err, read())
	}
	f.tasks.Hooks = hooks
	if ids, err := f.tasks.StartFirstBackups(ctx); err != nil || len(ids) != 1 || ids[0] != 4242 {
		t.Fatalf("the start: %v %v", ids, err)
	}
	if n := read(); n.Task != 4242 || n.Pending || note() {
		t.Fatalf("the report: %+v, note %v", n, note())
	}
	if ids, err := f.tasks.StartFirstBackups(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("it was started again: %v %v", ids, err)
	}
	// the record of the task in the report failed: the task is there, and no second backup is started
	var id int64
	if err := f.sys.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by) VALUES ($1, 'done', 'backup.run', 'first', $2) RETURNING id`,
		KindRun, "restore:"+strconv.FormatInt(restoreID, 10)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.sys.Exec(ctx, `UPDATE kingres_cp.backup_restore SET result = (result - 'firstBackupTask') || '{"firstBackupPending": true, "big": 9007199254740993}' WHERE id = $1`, restoreID); err != nil {
		t.Fatal(err)
	}
	f.tasks.Hooks = refusingHooks{hooks}
	defer func() { f.tasks.Hooks = hooks }()
	if ids, err := f.tasks.StartFirstBackups(ctx); err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatalf("a second backup was asked for: %v %v", ids, err)
	}
	row, err := catalog.GetRestore(ctx, f.sys, restoreID)
	if err != nil || !strings.Contains(string(row.Result), "9007199254740993") {
		t.Fatalf("a number of the report changed: %s %v", row.Result, err)
	}
}
