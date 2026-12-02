// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package schedule_test

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
)

// kindAlerts is a sink that remembers the alerts by kind and subject, and can list the open subjects of a kind.
type kindAlerts struct {
	mu     sync.Mutex
	open   map[string]map[string]string // kind -> subject -> severity
	levels map[string]string
}

func (k *kindAlerts) Raise(_ context.Context, kind, severity, subject, _ string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.open == nil {
		k.open, k.levels = map[string]map[string]string{}, map[string]string{}
	}
	if k.open[kind] == nil {
		k.open[kind] = map[string]string{}
	}
	k.open[kind][subject] = severity
	k.levels[kind] = severity
	return nil
}

func (k *kindAlerts) Clear(_ context.Context, kind, subject string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.open[kind], subject)
	return nil
}

func (k *kindAlerts) OpenSubjects(_ context.Context, kind string) ([]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []string
	for s := range k.open[kind] {
		out = append(out, s)
	}
	sort.Strings(out)
	return out, nil
}

func (k *kindAlerts) subjects(kind string) []string {
	out, _ := k.OpenSubjects(context.Background(), kind)
	return out
}

// the alerts of the state of the catalogue (design 23): backupOverdue, repositoryFull, noVerifiedBackup, restoreNeedsAttention and restoreRunning
func TestTheAlertsOfTheStateOfTheCatalogue(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	al := &kindAlerts{}
	e.tk.Alerts = al
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := e.sys.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}

	// backupOverdue: an hourly incremental schedule, made 80 minutes before the tick, is on time; 100 minutes it is not; a complete run of the schedule makes it on time
	hourly := e.add(t, "hourly", "incremental", "0 * * * *", tp(base.Add(24*time.Hour)))
	exec(`UPDATE kingres_cp.backup_schedule SET created_at = $2 WHERE id = $1`, hourly.ID, base.Add(-80*time.Minute))
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if got := al.subjects(schedule.AlertBackupOverdue); len(got) != 0 {
		t.Fatalf("80 minutes: %v", got)
	}
	exec(`UPDATE kingres_cp.backup_schedule SET created_at = $2 WHERE id = $1`, hourly.ID, base.Add(-100*time.Minute))
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if got := al.subjects(schedule.AlertBackupOverdue); len(got) != 1 || got[0] != schedule.ScheduleSubject(hourly.ID) || al.levels[schedule.AlertBackupOverdue] != "warning" {
		t.Fatalf("100 minutes: %v %v", got, al.levels)
	}
	exec(`INSERT INTO kingres_cp.backup_run (trigger, schedule_id, kind, repository_id, state, started_at, finished_at, actor) VALUES ('schedule', $1, 'incremental', $2, 'complete', $3, $3, 'test')`,
		hourly.ID, e.repoID, base.Add(-10*time.Minute))
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if got := al.subjects(schedule.AlertBackupOverdue); len(got) != 0 {
		t.Fatalf("after a complete run: %v", got)
	}
	// a failed run does not count; a schedule that is switched off or deleted clears its alert
	exec(`UPDATE kingres_cp.backup_run SET state = 'failed' WHERE schedule_id = $1`, hourly.ID)
	if _, err := e.tk.Once(ctx); err != nil || len(al.subjects(schedule.AlertBackupOverdue)) != 1 {
		t.Fatalf("a failed run: %v %v", err, al.subjects(schedule.AlertBackupOverdue))
	}
	if err := catalog.DeleteSchedule(ctx, e.sys, hourly.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tk.Once(ctx); err != nil || len(al.subjects(schedule.AlertBackupOverdue)) != 0 {
		t.Fatalf("a deleted schedule: %v %v", err, al.subjects(schedule.AlertBackupOverdue))
	}
	// paused backups are not overdue and the pause does not clear what was raised
	again := e.add(t, "again", "full", "0 * * * *", tp(base.Add(24*time.Hour)))
	exec(`UPDATE kingres_cp.backup_schedule SET created_at = $2 WHERE id = $1`, again.ID, base.Add(-5*time.Hour))
	if _, err := e.tk.Once(ctx); err != nil || len(al.subjects(schedule.AlertBackupOverdue)) != 1 {
		t.Fatalf("%v %v", err, al.subjects(schedule.AlertBackupOverdue))
	}
	if err := catalog.SetPaused(ctx, e.sys, true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tk.Once(ctx); err != nil || len(al.subjects(schedule.AlertBackupOverdue)) != 1 {
		t.Fatalf("paused: %v %v", err, al.subjects(schedule.AlertBackupOverdue))
	}
	if err := catalog.SetPaused(ctx, e.sys, false); err != nil {
		t.Fatal(err)
	}

	// repositoryFull: the repository is a directory, its room is read through catalog.FreePercentOf; exactly at the limit (5 by default) is not full
	exec(`UPDATE kingres_cp.backup_repository SET config = '{"directory":"/x"}'::jsonb WHERE id = $1`, e.repoID)
	old := catalog.FreePercentOf
	defer func() { catalog.FreePercentOf = old }()
	free := 40.0
	catalog.FreePercentOf = func(string) (float64, error) { return free, nil }
	if _, err := e.tk.Once(ctx); err != nil || len(al.subjects(schedule.AlertRepositoryFull)) != 0 {
		t.Fatalf("40 percent free: %v %v", err, al.subjects(schedule.AlertRepositoryFull))
	}
	free = 5
	if _, err := e.tk.Once(ctx); err != nil || len(al.subjects(schedule.AlertRepositoryFull)) != 0 {
		t.Fatalf("5 percent free: %v %v", err, al.subjects(schedule.AlertRepositoryFull))
	}
	free = 4.9
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if got := al.subjects(schedule.AlertRepositoryFull); len(got) != 1 || got[0] != schedule.RepositorySubject(e.repoID) || al.levels[schedule.AlertRepositoryFull] != "critical" {
		t.Fatalf("4.9 percent free: %v %v", got, al.levels)
	}
	free = 30
	if _, err := e.tk.Once(ctx); err != nil || len(al.subjects(schedule.AlertRepositoryFull)) != 0 {
		t.Fatalf("room made: %v %v", err, al.subjects(schedule.AlertRepositoryFull))
	}

	// noVerifiedBackup is off by default; with alerts.noVerifiedBackupDays at 30 a lineage whose backups were never verified and began 40 days ago raises it
	exec(`INSERT INTO kingres_cp.backup_lineage (repository_id, group_id, system_identifier, actor) VALUES ($1, 2, '7002', 'test')`, e.repoID)
	exec(`INSERT INTO kingres_cp.backup_backup (lineage_id, label, kind, pg_major, state, created_at, actor) VALUES ((SELECT id FROM kingres_cp.backup_lineage WHERE group_id = 2), '20261020T000000Z', 'full', 18, 'complete', $1, 'test')`,
		base.Add(-40*24*time.Hour))
	if _, err := e.tk.Once(ctx); err != nil || len(al.subjects(schedule.AlertNoVerifiedBackup)) != 0 {
		t.Fatalf("off by default: %v %v", err, al.subjects(schedule.AlertNoVerifiedBackup))
	}
	tx, err := e.sys.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.PatchSettings(ctx, tx, []byte(`{"alerts":{"noVerifiedBackupDays":30}}`)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if got := al.subjects(schedule.AlertNoVerifiedBackup); len(got) != 1 || got[0] != schedule.LineageSubject(2) {
		t.Fatalf("never verified: %v", got)
	}
	exec(`UPDATE kingres_cp.backup_backup SET state = 'verified', verified_at = $1 WHERE label = '20261020T000000Z'`, base.Add(-2*24*time.Hour))
	if _, err := e.tk.Once(ctx); err != nil || len(al.subjects(schedule.AlertNoVerifiedBackup)) != 0 {
		t.Fatalf("verified: %v %v", err, al.subjects(schedule.AlertNoVerifiedBackup))
	}

	// restoreRunning (info) while a restore of a cluster or an instance runs; restoreNeedsAttention (critical) for one that is paused
	exec(`INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by) VALUES ('backup.restore.cluster', 'running', 'cluster', 'backup-restore', 'test')`)
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if got := al.subjects(schedule.AlertRestoreRunning); len(got) != 1 || al.levels[schedule.AlertRestoreRunning] != "info" || len(al.subjects(schedule.AlertRestoreNeedsAttention)) != 0 {
		t.Fatalf("running: %v %v", got, al.subjects(schedule.AlertRestoreNeedsAttention))
	}
	exec(`UPDATE kingres_cp.task SET state = 'paused' WHERE kind = 'backup.restore.cluster'`)
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if got := al.subjects(schedule.AlertRestoreNeedsAttention); len(got) != 1 || al.levels[schedule.AlertRestoreNeedsAttention] != "critical" {
		t.Fatalf("paused: %v %v", got, al.levels)
	}
	if len(al.subjects(schedule.AlertRestoreRunning)) != 0 {
		t.Fatalf("a paused restore is not running: %v", al.subjects(schedule.AlertRestoreRunning))
	}
	exec(`UPDATE kingres_cp.task SET state = 'done' WHERE kind = 'backup.restore.cluster'`)
	if _, err := e.tk.Once(ctx); err != nil || len(al.subjects(schedule.AlertRestoreNeedsAttention)) != 0 {
		t.Fatalf("done: %v %v", err, al.subjects(schedule.AlertRestoreNeedsAttention))
	}
	// the restore of a table does not hold the cluster: no alert of a restore that is running
	exec(`INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by) VALUES ('backup.restore.table', 'running', 'cluster', 'backup-restore', 'test')`)
	if _, err := e.tk.Once(ctx); err != nil || len(al.subjects(schedule.AlertRestoreRunning)) != 0 {
		t.Fatalf("a table restore: %v %v", err, al.subjects(schedule.AlertRestoreRunning))
	}

	// switched off: every one of them is cleared
	free = 1
	exec(`UPDATE kingres_cp.task SET state = 'paused' WHERE kind = 'backup.restore.table'`)
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if len(al.subjects(schedule.AlertRepositoryFull)) == 0 || len(al.subjects(schedule.AlertRestoreNeedsAttention)) == 0 {
		t.Fatalf("not raised before the switch-off: %v", al.open)
	}
	if err := catalog.SetEnabled(ctx, e.sys, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{schedule.AlertBackupOverdue, schedule.AlertRepositoryFull, schedule.AlertNoVerifiedBackup, schedule.AlertRestoreNeedsAttention, schedule.AlertRestoreRunning} {
		if got := al.subjects(kind); len(got) != 0 {
			t.Errorf("%s is still open after the switch-off: %v", kind, got)
		}
	}
}
