// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
)

func deleteIn(t *testing.T, e *env, id int64, enabled bool) (catalog.Repository, error) {
	t.Helper()
	ctx := context.Background()
	if err := catalog.SetEnabled(ctx, e.sys, enabled); err != nil {
		t.Fatal(err)
	}
	tx, err := e.sys.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := catalog.DeleteRepository(ctx, tx, id)
	if err != nil {
		_ = tx.Rollback(ctx)
		return r, err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return r, nil
}

func count(t *testing.T, e *env, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.sys.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A repository goes only when nothing needs it, and the refusal names every reason; what only described it goes with it, and what only pointed at it is let go.
func TestARepositoryIsDeletedOnlyWhenNothingNeedsIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	cfg := json.RawMessage(`{"path":"/var/lib/kingres/repositories/main"}`)
	r, err := catalog.CreateRepository(ctx, e.sys, "main", "directory", cfg, nil, "cluster-1", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deleteIn(t, e, 999, false); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatalf("a repository that is not there: %v", err)
	}

	// the reasons, each on its own and all at once
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_repository SET cluster_default = true WHERE id = $1`, r.ID); err != nil {
		t.Fatal(err)
	}
	var lineage int64
	if err := e.sys.QueryRow(ctx, `INSERT INTO kingres_cp.backup_lineage (repository_id, group_id, system_identifier, actor) VALUES ($1, 0, '7001', 'a') RETURNING id`, r.ID).Scan(&lineage); err != nil {
		t.Fatal(err)
	}
	var backup int64
	if err := e.sys.QueryRow(ctx, `INSERT INTO kingres_cp.backup_backup (lineage_id, label, kind, pg_major, state, actor) VALUES ($1, '20261201T020000Z-F', 'full', 18, 'complete', 'a') RETURNING id`, lineage).Scan(&backup); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.CreateSchedule(ctx, e.sys, catalog.Schedule{Name: "nightly", Enabled: true, Cron: "0 2 * * *", Timezone: "UTC", Kind: "full", RepositoryID: &r.ID}, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.backup_restore_point (name, trigger, nodes, state, repository_id, actor) VALUES ('rp1', 'manual', '[]', 'taken', $1, 'a')`, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.backup_run (trigger, kind, repository_id, state, actor) VALUES ('manual', 'full', $1, 'running', 'a')`, r.ID); err != nil {
		t.Fatal(err)
	}
	_, err = deleteIn(t, e, r.ID, true)
	var iu *catalog.InUseError
	if !errors.As(err, &iu) || len(iu.Reasons) != 5 {
		t.Fatalf("every reason is named: %v", err)
	}
	for _, want := range []string{"switched on", "schedule(s) name it (nightly)", "backup run(s) are writing", "restore point(s) need it (rp1)", "1 backup(s) that retention still keeps"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	if count(t, e, `SELECT count(*) FROM kingres_cp.backup_repository WHERE id = $1`, r.ID) != 1 {
		t.Fatal("a refusal removed the row")
	}

	// backup off: the default flag is no reason. The others are taken away one by one.
	_, err = deleteIn(t, e, r.ID, false)
	if !errors.As(err, &iu) || len(iu.Reasons) != 4 {
		t.Fatalf("while backup is off: %v", err)
	}
	for _, q := range []string{
		`DELETE FROM kingres_cp.backup_schedule`,
		`UPDATE kingres_cp.backup_run SET state = 'complete'`,
		`UPDATE kingres_cp.backup_restore_point SET state = 'expired'`,
	} {
		if _, err := e.sys.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_, err = deleteIn(t, e, r.ID, false)
	if !errors.As(err, &iu) || len(iu.Reasons) != 1 || !strings.Contains(iu.Reasons[0], "retention still keeps") {
		t.Fatalf("only the backup is left: %v", err)
	}
	// an expired backup is no reason: retention has let it go
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_backup SET state = 'expired' WHERE id = $1`, backup); err != nil {
		t.Fatal(err)
	}
	if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.backup_retention (repository_id, policy, actor) VALUES ($1, '{}', 'a')`, r.ID); err != nil {
		t.Fatal(err)
	}
	got, err := deleteIn(t, e, r.ID, false)
	if err != nil || got.ID != r.ID {
		t.Fatalf("nothing needs it now: %+v %v", got, err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM kingres_cp.backup_repository`,
		`SELECT count(*) FROM kingres_cp.backup_lineage`,
		`SELECT count(*) FROM kingres_cp.backup_backup`,
		`SELECT count(*) FROM kingres_cp.backup_run`,
		`SELECT count(*) FROM kingres_cp.backup_retention`,
	} {
		if n := count(t, e, q); n != 0 {
			t.Errorf("%s: %d left", q, n)
		}
	}
	// the restore point stays as a record, with no repository
	if n := count(t, e, `SELECT count(*) FROM kingres_cp.backup_restore_point WHERE repository_id IS NULL`); n != 1 {
		t.Errorf("the restore point: %d", n)
	}
	if _, err := deleteIn(t, e, r.ID, false); !errors.Is(err, catalog.ErrNotFound) {
		t.Errorf("twice: %v", err)
	}
}

// A repository is not deleted while a restore is planned or running (a paused restore task keeps its restore running): the restore row does not name the repository
// that its plan chose, so the check is for any repository. A restore that has ended is no reason.
func TestARepositoryIsNotDeletedWhileARestoreIsOpen(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	cfg := json.RawMessage(`{"path":"/var/lib/kingres/repositories/main"}`)
	r, err := catalog.CreateRepository(ctx, e.sys, "main", "directory", cfg, nil, "cluster-1", "admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"planned", "running"} {
		if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.backup_restore (kind, target, state, actor) VALUES ('database', '{}', $1, 'a')`, state); err != nil {
			t.Fatal(err)
		}
		_, err = deleteIn(t, e, r.ID, false)
		var iu *catalog.InUseError
		if !errors.As(err, &iu) || len(iu.Reasons) != 1 || !strings.Contains(iu.Reasons[0], "restore(s)") {
			t.Fatalf("a restore that is %s: %v", state, err)
		}
		if _, err := e.sys.Exec(ctx, `DELETE FROM kingres_cp.backup_restore`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.backup_restore (kind, target, state, actor) VALUES ('database', '{}', 'completed', 'a')`); err != nil {
		t.Fatal(err)
	}
	if _, err := deleteIn(t, e, r.ID, false); err != nil {
		t.Fatalf("a restore that has ended is no reason: %v", err)
	}
}
