// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterhooks

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// recordingDB is a catalog.DB that records the statements and answers "UPDATE n" for each.
type recordingDB struct {
	sql  []string
	rows map[string]int64 // statement prefix -> rows affected
}

func (d *recordingDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.sql = append(d.sql, sql)
	for p, n := range d.rows {
		if strings.HasPrefix(sql, p) {
			return pgconn.NewCommandTag("UPDATE " + itoa(n)), nil
		}
	}
	return pgconn.NewCommandTag("UPDATE 0"), nil
}
func (d *recordingDB) Query(context.Context, string, ...any) (pgx.Rows, error) { panic("unused") }
func (d *recordingDB) QueryRow(context.Context, string, ...any) pgx.Row        { panic("unused") }

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}

// The restore ends the unfinished upgrade in the restored system database (design 24, item c): the state of the cluster becomes none, after the tasks are ended and before the
// schedules move; the result says whether anything was cleared, and a database whose state is none already is left as it is.
func TestReconcileClearsTheStateOfTheUpgrade(t *testing.T) {
	db := &recordingDB{rows: map[string]int64{"UPDATE kingres_cp.cluster_upgrade_state": 1, "UPDATE kingres_cp.task": 3}}
	res, err := Reconcile(context.Background(), db, ReconcileInput{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.UpgradeCleared || res.TasksEnded != 3 || len(db.sql) != 3 {
		t.Fatalf("%+v %d", res, len(db.sql))
	}
	if !strings.HasPrefix(db.sql[0], "UPDATE kingres_cp.task") || !strings.Contains(db.sql[1], "cluster_upgrade_state SET state = 'none'") || !strings.Contains(db.sql[1], "WHERE state <> 'none'") ||
		!strings.Contains(db.sql[2], "backup_schedule") {
		t.Fatalf("the order: %v", db.sql)
	}
	db = &recordingDB{rows: map[string]int64{"UPDATE kingres_cp.task": 1}}
	if res, err = Reconcile(context.Background(), db, ReconcileInput{}); err != nil || res.UpgradeCleared {
		t.Fatalf("none already: %v %+v", err, res)
	}
}
