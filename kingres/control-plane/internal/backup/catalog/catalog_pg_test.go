// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

type env struct {
	in  *pgtest.Instance
	sys *pgx.Conn
}

func newEnv(t *testing.T) *env {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	e := &env{in: in, sys: in.Connect(t, sysdb.Database)}
	if _, err := sysdb.Migrate(ctx, e.sys); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestMigrationsOfTheBackupFeature(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for _, tbl := range []string{"backup_repository", "backup_lineage", "backup_backup", "backup_run", "backup_restore_point", "backup_schedule", "backup_retention",
		"backup_verification", "backup_restore", "backup_barrier_hold", "backup_state"} {
		var n int
		if err := e.sys.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'kingres_cp' AND table_name = $1`, tbl).Scan(&n); err != nil || n != 1 {
			t.Errorf("table %s: %d %v", tbl, n, err)
		}
	}
	// no table holds a secret: no column is named like one (the two ids of the secrets that the shared credential store keeps for a repository are names, not secrets)
	rows, err := e.sys.Query(ctx, `SELECT table_name, column_name FROM information_schema.columns WHERE table_schema = 'kingres_cp' AND table_name LIKE 'backup\_%'
		AND (column_name ~* '(secret|password|passphrase|access_key|private)') AND column_name !~ '^(s3|key)_secret_id$'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var tb, col string
		_ = rows.Scan(&tb, &col)
		t.Errorf("column %s.%s looks like a secret", tb, col)
	}
	var v int
	if err := e.sys.QueryRow(ctx, `SELECT max(version) FROM kingres_cp.schema_migration`).Scan(&v); err != nil || v < 54 {
		t.Fatalf("version %d %v", v, err)
	}
}

func TestSwitchIsReadAtEveryDecision(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if on, err := catalog.Enabled(ctx, e.sys); err != nil || on {
		t.Fatalf("a cluster that never switched it on: %v %v", on, err)
	}
	if err := catalog.SetEnabled(ctx, e.sys, true); err != nil {
		t.Fatal(err)
	}
	if on, _ := catalog.Enabled(ctx, e.sys); !on {
		t.Fatal("the switch was not read after it was set")
	}
	// a second connection sees the change at once: nothing is cached
	other := e.in.Connect(t, sysdb.Database)
	if on, _ := catalog.Enabled(ctx, other); !on {
		t.Fatal("another session does not see the switch")
	}
	if err := catalog.SetPaused(ctx, e.sys, true); err != nil {
		t.Fatal(err)
	}
	if p, _ := catalog.Paused(ctx, other); !p {
		t.Fatal("the pause")
	}
	// an unreadable value stops new work: it is an error, not "off" and not "on"
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.cluster_setting SET value = '"yes"'::jsonb WHERE key = 'backup.enabled'`); err != nil {
		t.Fatal(err)
	}
	if on, err := catalog.Enabled(ctx, e.sys); err == nil || on {
		t.Fatalf("an unreadable switch: %v %v", on, err)
	}
	// the database is unreachable
	closed := e.in.Connect(t, sysdb.Database)
	_ = closed.Close(ctx)
	if _, err := catalog.Enabled(ctx, closed); err == nil {
		t.Fatal("a closed connection read as a value")
	}
}

func TestSettingsPersistAndRefuseWhatIsInvalid(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s, err := catalog.LoadSettings(ctx, e.sys)
	if err != nil || s != settings.Defaults() {
		t.Fatalf("%v", err)
	}
	patch := func(p string) (settings.Settings, error) {
		tx, err := e.sys.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s, err := catalog.PatchSettings(ctx, tx, []byte(p))
		if err != nil {
			_ = tx.Rollback(ctx)
			return s, err
		}
		return s, tx.Commit(ctx)
	}
	got, err := patch(`{"archive":{"timeoutSeconds":600}}`)
	if err != nil || got.Archive.TimeoutSeconds != 600 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := patch(`{"archive":{"timeoutSeconds":5}}`); err == nil {
		t.Fatal("an invalid patch was stored")
	}
	if _, err := patch(`{"archive":{"nonsense":5}}`); err == nil {
		t.Fatal("an unknown setting was stored")
	}
	again, _ := catalog.LoadSettings(ctx, e.sys)
	if again.Archive.TimeoutSeconds != 600 {
		t.Fatalf("the stored document after a refused patch: %+v", again.Archive)
	}
	// two administrators change different settings at once: both changes survive
	var wg sync.WaitGroup
	for _, p := range []string{`{"summaries":{"keepDays":30}}`, `{"probe":{"megabytes":128}}`, `{"retention":{"keepVerifiedDays":60}}`} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := e.in.Connect(t, sysdb.Database)
			tx, err := c.Begin(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := catalog.PatchSettings(ctx, tx, []byte(p)); err != nil {
				t.Error(err)
				_ = tx.Rollback(ctx)
				return
			}
			if err := tx.Commit(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	final, _ := catalog.LoadSettings(ctx, e.sys)
	if final.Summaries.KeepDays != 30 || final.Probe.Megabytes != 128 || final.Retention.KeepVerifiedDays != 60 || final.Archive.TimeoutSeconds != 600 {
		t.Fatalf("a concurrent change was lost: %+v", final)
	}
	// a stored document that no longer validates is an error for the reader
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.cluster_setting SET value = '{"archive":{"timeoutSeconds":1}}'::jsonb WHERE key = 'backup.settings'`); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.LoadSettings(ctx, e.sys); err == nil {
		t.Fatal("an invalid stored document was read")
	}
}

// A stored document that no longer validates cannot be read, but a patch can repair it: PatchSettings lays the patch over the readable part of the row and validates the result.
func TestAPatchRepairsAStoredSettingsDocumentThatNoLongerValidates(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	// timeoutSeconds 1 is below its range (30..3600); keepDays 30 and keepVerifiedDays 60 are valid values that must survive.
	const broken = `{"archive":{"timeoutSeconds":1},"summaries":{"keepDays":30},"retention":{"keepVerifiedDays":60}}`
	if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2::jsonb) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, catalog.KeySettings, broken); err != nil {
		t.Fatal(err)
	}
	rawRow := func() string {
		var raw []byte
		if err := e.sys.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, catalog.KeySettings).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	patch := func(p string) (settings.Settings, error) {
		tx, err := e.sys.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s, err := catalog.RepairSettings(ctx, tx, []byte(p))
		if err != nil {
			_ = tx.Rollback(ctx)
			return s, err
		}
		return s, tx.Commit(ctx)
	}
	before := rawRow()

	// (c) the reader still refuses the document
	if _, err := catalog.LoadSettings(ctx, e.sys); !errors.Is(err, catalog.ErrStoredSettingsInvalid) {
		t.Fatalf("LoadSettings of the broken document: %v", err)
	}

	// (b) a patch that does not fix it gets the ordinary validation error, and the row is unchanged
	_, err := patch(`{"probe":{"megabytes":128}}`)
	var verr *settings.ValidationError
	if err == nil || errors.Is(err, catalog.ErrStoredSettingsInvalid) || !errors.As(err, &verr) {
		t.Fatalf("a patch that leaves the document invalid: %v", err)
	}
	if got := rawRow(); got != before {
		t.Fatalf("the row changed after a refused patch: %s", got)
	}
	if _, err := catalog.LoadSettings(ctx, e.sys); !errors.Is(err, catalog.ErrStoredSettingsInvalid) {
		t.Fatalf("LoadSettings after the refused patch: %v", err)
	}

	// (d) a step of the service (PatchSettings, not the repair of an operator) does not repair the document on the way: it fails, and the row is unchanged
	{
		tx, err := e.sys.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = catalog.PatchSettings(ctx, tx, []byte(`{"archive":{"timeoutSeconds":600}}`))
		_ = tx.Rollback(ctx)
		if !errors.Is(err, catalog.ErrStoredSettingsInvalid) {
			t.Fatalf("PatchSettings of a broken document: %v", err)
		}
		if got := rawRow(); got != before {
			t.Fatalf("the row changed after PatchSettings: %s", got)
		}
	}

	// (a) a patch that fixes it is stored, and the values that were valid are kept
	got, err := patch(`{"archive":{"timeoutSeconds":600}}`)
	if err != nil || got.Archive.TimeoutSeconds != 600 {
		t.Fatalf("%+v %v", got, err)
	}
	again, err := catalog.LoadSettings(ctx, e.sys)
	if err != nil {
		t.Fatalf("the repaired document does not parse: %v", err)
	}
	if again.Archive.TimeoutSeconds != 600 || again.Summaries.KeepDays != 30 || again.Retention.KeepVerifiedDays != 60 {
		t.Fatalf("the repaired document lost a valid value: %+v", again)
	}
	if again.Probe != settings.Defaults().Probe {
		t.Fatalf("a setting that was not stored changed: %+v", again.Probe)
	}

	// (e) a stored document with a name this version does not know, or a value of the wrong type, is not repaired: the patch would drop that value without anyone
	// choosing it. The answer stays ErrStoredSettingsInvalid (422) and the row is unchanged.
	for _, doc := range []string{
		`{"archive":{"timeoutSeconds":600},"nosuchsetting":1,"summaries":{"keepDays":30}}`,
		`{"archive":{"timeoutSeconds":600},"summaries":{"keepDays":"30"}}`,
	} {
		if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.cluster_setting SET value = $2::jsonb WHERE key = $1`, catalog.KeySettings, doc); err != nil {
			t.Fatal(err)
		}
		was := rawRow()
		if _, err := patch(`{"probe":{"megabytes":128}}`); !errors.Is(err, catalog.ErrStoredSettingsInvalid) {
			t.Fatalf("a repair of %s: %v", doc, err)
		}
		if got := rawRow(); got != was {
			t.Fatalf("the row of %s changed: %s", doc, got)
		}
	}
}

func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func TestRepositoriesLineagesAndBackups(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	cfg := json.RawMessage(`{"path":"/var/lib/kingres/repositories/main"}`)
	r, err := catalog.CreateRepository(ctx, e.sys, "main", "directory", cfg, nil, "cluster-1", "admin")
	if err != nil || r.State != "new" || string(r.Encryption) != `{"mode": "none"}` && string(r.Encryption) != `{"mode":"none"}` || r.CredGeneration != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := catalog.CreateRepository(ctx, e.sys, "main", "directory", cfg, nil, "cluster-1", "admin"); pgCode(err) != "23505" {
		t.Fatalf("a second repository of the same name: %v", err)
	}
	for _, bad := range []string{"", "-x", "a b", "a/b", strings.Repeat("x", 64)} {
		if _, err := catalog.CreateRepository(ctx, e.sys, bad, "directory", cfg, nil, "c", "a"); pgCode(err) != "23514" {
			t.Errorf("the name %q: %v", bad, err)
		}
	}
	if _, err := catalog.CreateRepository(ctx, e.sys, "x", "ftp", cfg, nil, "c", "a"); pgCode(err) != "23514" {
		t.Errorf("a kind that is not one: %v", err)
	}
	if err := catalog.RecordProbe(ctx, e.sys, r.ID, true, "", map[string]any{"servers": 1}); err != nil {
		t.Fatal(err)
	}
	if got, _ := catalog.GetRepository(ctx, e.sys, r.ID); got.State != "ready" || got.LastProbeAt == nil {
		t.Fatalf("%+v", got)
	}
	_ = catalog.RecordProbe(ctx, e.sys, r.ID, false, "server s2 cannot reach it", nil)
	if got, _ := catalog.GetRepository(ctx, e.sys, r.ID); got.State != "unreachable" || got.StateDetail == "" {
		t.Fatalf("%+v", got)
	}
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_repository SET state = 'retired' WHERE id = $1`, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := catalog.RecordProbe(ctx, e.sys, r.ID, true, "", nil); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatalf("a probe of a retired repository must not bring it back: %v", err)
	}
	if _, err := catalog.GetRepository(ctx, e.sys, 9999); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	// one default at most
	r2, _ := catalog.CreateRepository(ctx, e.sys, "second", "directory", cfg, nil, "cluster-1", "admin")
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_repository SET cluster_default = true`); pgCode(err) != "23505" {
		t.Fatalf("two defaults: %v", err)
	}
	if rs, _ := catalog.ListRepositories(ctx, e.sys); len(rs) != 2 {
		t.Fatalf("%d", len(rs))
	}

	// a lineage is (repository, group, system identifier): an instance made again is a new lineage (R5)
	l := repo.Lineage{GroupID: 0, SystemIdentifier: "7000000000000000001"}
	a, err := catalog.EnsureLineage(ctx, e.sys, r2.ID, l, "admin")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := catalog.EnsureLineage(ctx, e.sys, r2.ID, l, "admin")
	c, _ := catalog.EnsureLineage(ctx, e.sys, r2.ID, repo.Lineage{GroupID: 0, SystemIdentifier: "7000000000000000002"}, "admin")
	if a.ID != b.ID || a.ID == c.ID {
		t.Fatalf("%d %d %d", a.ID, b.ID, c.ID)
	}
	if err := catalog.SetLineageState(ctx, e.sys, a.ID, "chain_broken"); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SetLineageState(ctx, e.sys, a.ID, "nonsense"); pgCode(err) != "23514" {
		t.Fatalf("%v", err)
	}

	// backups: a full has no parent, an incremental has one
	start := time.Date(2026, 12, 1, 0, 0, 1, 0, time.UTC)
	full := repo.BackupRecord{Lineage: l, Label: "20261201T000001Z-F", Kind: "full", PGMajor: 18, Timeline: 1, StartLSN: "0/2000028", EndLSN: "0/2000100", Files: 10, SizeBytes: 100, StoredBytes: 100,
		WALRanges: []repo.WALRange{{Timeline: 1, StartLSN: "0/2000028", EndLSN: "0/2000100"}}, WALSegmentSize: 16 << 20, StartedAt: start}
	run, err := catalog.StartRun(ctx, e.sys, nil, "manual", "full", r2.ID, "admin")
	if err != nil || run.State != "running" {
		t.Fatalf("%+v %v", run, err)
	}
	fb, err := catalog.UpsertBackup(ctx, e.sys, a.ID, &run.ID, full, "admin")
	// PostgreSQL 19 prints an LSN with eight digits after the slash (0/02000028), 18 with as many as it needs: the value is compared, not its text
	if err != nil || fb.State != "complete" || fb.StartLSN == nil {
		t.Fatalf("%+v %v", fb, err)
	}
	if got, perr := repo.ParseLSN(*fb.StartLSN); perr != nil || got != 0x2000028 {
		t.Fatalf("%+v %v", fb, err)
	}
	var ws, we string
	_ = e.sys.QueryRow(ctx, `SELECT wal_start, wal_end FROM kingres_cp.backup_backup WHERE id = $1`, fb.ID).Scan(&ws, &we)
	if ws != "000000010000000000000002" || we != "000000010000000000000002" {
		t.Fatalf("wal_start %s wal_end %s", ws, we)
	}
	inc := full
	inc.Label, inc.Kind, inc.ParentLabel = "20261201T000002Z-I", "incremental", full.Label
	if _, err := catalog.UpsertBackup(ctx, e.sys, a.ID, &run.ID, inc, "admin"); err != nil {
		t.Fatal(err)
	}
	bad := inc
	bad.Label, bad.ParentLabel = "20261201T000003Z-I", ""
	if _, err := catalog.UpsertBackup(ctx, e.sys, a.ID, nil, bad, "admin"); pgCode(err) != "23514" {
		t.Fatalf("an incremental without a parent: %v", err)
	}
	bad = full
	bad.Label, bad.ParentLabel = "20261201T000004Z-F", full.Label
	if _, err := catalog.UpsertBackup(ctx, e.sys, a.ID, nil, bad, "admin"); pgCode(err) != "23514" {
		t.Fatalf("a full backup with a parent: %v", err)
	}
	// the same backup again updates and does not duplicate
	full.Files = 11
	if _, err := catalog.UpsertBackup(ctx, e.sys, a.ID, nil, full, "admin"); err != nil {
		t.Fatal(err)
	}
	bs, _ := catalog.ListBackups(ctx, e.sys, a.ID)
	if len(bs) != 2 || bs[0].Files != 11 || bs[1].ParentLabel == nil || *bs[1].ParentLabel != full.Label {
		t.Fatalf("%+v", bs)
	}
	if err := catalog.FinishRun(ctx, e.sys, run.ID, "complete", map[string]int{"groups": 1}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.FinishRun(ctx, e.sys, 12345, "complete", nil); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatal(err)
	}
	// a repository that has lineages cannot be deleted by accident
	if _, err := e.sys.Exec(ctx, `DELETE FROM kingres_cp.backup_repository WHERE id = $1`, r2.ID); pgCode(err) != "23001" {
		t.Fatalf("%v", err)
	}
}

// The rows are caches of the repository (design 6.1): Rebuild fills them from it, and marks what the repository no longer has as expired.
func TestRebuildFromTheRepository(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r, _ := catalog.CreateRepository(ctx, e.sys, "main", "directory", json.RawMessage(`{}`), nil, "cluster-1", "admin")
	st := repo.NewMemStore()
	l0 := repo.Lineage{GroupID: 0, SystemIdentifier: "11"}
	l1 := repo.Lineage{GroupID: 1, SystemIdentifier: "22"}
	mk := func(l repo.Lineage, label, kind, parent string) repo.BackupRecord {
		return repo.BackupRecord{Lineage: l, Label: label, Kind: kind, ParentLabel: parent, PGMajor: 18, Timeline: 1, StartLSN: "0/2000028", EndLSN: "0/2000100", Files: 3}
	}
	for _, rec := range []repo.BackupRecord{mk(l0, "20261201T000001Z-F", "full", ""), mk(l0, "20261201T000002Z-I", "incremental", "20261201T000001Z-F"), mk(l1, "20261201T000001Z-F", "full", "")} {
		if err := repo.WriteBackupComplete(ctx, st, rec); err != nil {
			t.Fatal(err)
		}
	}
	// an archive-only lineage, and a backup that failed halfway
	_, _ = st.Put(ctx, "archive/2-33/00000001/000000010000000000000001", strings.NewReader("x"), repo.PutOptions{})
	_, _ = st.Put(ctx, repo.BackupDataKey(l1, "20261201T000009Z-F", "backup_label"), strings.NewReader("x"), repo.PutOptions{})

	res, err := catalog.Rebuild(ctx, e.sys, r.ID, st, "admin")
	if err != nil || res.Lineages != 3 || res.Backups != 3 {
		t.Fatalf("%+v %v", res, err)
	}
	if res2, err := catalog.Rebuild(ctx, e.sys, r.ID, st, "admin"); err != nil || res2 != res {
		t.Fatalf("a second rebuild must change nothing: %+v %v", res2, err)
	}
	var n int
	_ = e.sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.backup_backup`).Scan(&n)
	if n != 3 {
		t.Fatalf("%d rows", n)
	}
	// the repository loses a backup: the row is marked, not deleted
	_ = st.Delete(ctx, repo.BackupPrefix(l0, "20261201T000002Z-I")+repo.CompleteName)
	if _, err := catalog.Rebuild(ctx, e.sys, r.ID, st, "admin"); err != nil {
		t.Fatal(err)
	}
	var state string
	_ = e.sys.QueryRow(ctx, `SELECT state FROM kingres_cp.backup_backup WHERE label = '20261201T000002Z-I'`).Scan(&state)
	if state != "expired" {
		t.Fatalf("state %q", state)
	}
}

// --- the exclusion triggers (migration 0054) against the mirror of the in-memory store, for every pair ---

type taskCase struct {
	kind, input string
}

func insertTask(ctx context.Context, c interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, kind string, state task.State, subject, input string) (int64, error) {
	var id int64
	err := c.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, created_by) VALUES ($1, $2, 't', $3, $4::jsonb, 'test') RETURNING id`,
		kind, string(state), subject, input).Scan(&id)
	return id, err
}

func TestExclusionTriggersAgreeWithTheMirrorForEveryPair(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	kinds := []string{
		"backup.enable", "backup.disable", "backup.run", "backup.restorepoint", "backup.expire", "backup.verify", "backup.restore.table", "backup.restore.database",
		"backup.restore.cluster", "backup.restore.instance", "backup.restore.rollback", "backup.restore.cleanup", "backup.repository.probe", "backup.repository.credentials", "backup.catalog.rebuild",
		"backup.archive.abandon", "server.add", "server.remove", "server.leave", "server.failover", "replication.restorePreferredPrimaries", "config.restart", "config.apply",
		"preload.update", "preload.check", "rebalance", "bucket.split", "schema.move", "wal.move", "cluster.upgrade", "cluster.upgrade.image", "database.create",
	}
	newInputs := []string{`{}`, `{"groups":[1]}`, `{"groups":[2]}`, `{"groups":[1,3]}`, `{"groups":[]}`}
	otherInputs := []string{`{}`, `{"groupId":2}`}
	states := []task.State{task.Pending, task.Running, task.Paused, task.Done, task.Failed}
	checked, refused := 0, map[string]int{}
	for _, other := range kinds {
		for _, oin := range otherInputs {
			if oin != `{}` && other != "backup.restore.instance" {
				continue
			}
			for _, st := range states {
				// one transaction for each first task: the second task is tried under a savepoint and rolled back, so that nothing is committed and every pair is a
				// check of the trigger alone
				tx, err := e.sys.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := insertTask(ctx, tx, other, st, "other", oin); err != nil {
					t.Fatalf("the first task %s/%s: %v", other, st, err)
				}
				for _, nk := range kinds {
					for _, nin := range newInputs {
						if nin != `{}` && nk != "server.failover" && nk != "replication.restorePreferredPrimaries" {
							continue
						}
						if _, err := tx.Exec(ctx, `SAVEPOINT p`); err != nil {
							t.Fatal(err)
						}
						_, err := insertTask(ctx, tx, nk, task.Pending, "new", nin)
						if _, rerr := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT p`); rerr != nil {
							t.Fatal(rerr)
						}
						want, _ := task.BackupExclusion(nk, json.RawMessage(nin), []task.Task{{Kind: other, State: st, Input: json.RawMessage(oin)}})
						got := pgCode(err)
						if err != nil && got == "" {
							t.Fatalf("%s after %s: %v", nk, other, err)
						}
						checked++
						switch {
						case want != "" && got != want:
							t.Errorf("a %s %s is refused with %q by the database after a %s %s, the mirror says %q", nk, nin, got, st, other, want)
						case want == "" && got >= "KX013" && got <= "KX016":
							t.Errorf("a %s %s is refused with %s by the database after a %s %s, the mirror says it is not", nk, nin, got, st, other)
						}
						if want != "" {
							refused[want]++
						}
					}
				}
				_ = tx.Rollback(ctx)
			}
		}
	}
	for _, c := range []string{"KX013", "KX014", "KX015", "KX016"} {
		if refused[c] == 0 {
			t.Errorf("no pair was ever refused with %s: the matrix does not reach it", c)
		}
	}
	t.Logf("%d pairs checked, refusals by code: %v", checked, refused)
}

// A paused task that is resumed is checked again, and the check happens under the advisory lock (the check and the write are one step).
func TestAPausedBackupTaskIsCheckedWhenItResumes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id, err := insertTask(ctx, e.sys, "backup.run", task.Paused, "run", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := insertTask(ctx, e.sys, "server.failover", task.Running, "fo", `{"groups":[1]}`); err != nil {
		t.Fatalf("a failover is never refused for a paused backup: %v", err)
	}
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.task SET state = 'running' WHERE id = $1`, id); pgCode(err) != "KX013" {
		t.Fatalf("resuming a backup beside a failover: %v", err)
	}
	// a change of state that is not a resume is not checked: a backup that ends is not refused
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.task SET state = 'failed' WHERE id = $1`, id); err != nil {
		t.Fatalf("ending a paused backup: %v", err)
	}
}

// Two starts at the same time are ordered by the lock: the second is refused or waits, never both created (the check and the insert are one step).
func TestARestoreAndABackupCannotBothStart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	kinds := []string{"backup.restore.cluster", "backup.run"}
	for i := range kinds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := e.in.Connect(t, sysdb.Database)
			_, errs[i] = insertTask(ctx, c, kinds[i], task.Pending, fmt.Sprintf("race-%d", i), `{}`)
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("a restore and a backup were both created (%d): %v", ok, errs)
	}
}

// While the state of the cluster is mixed (migration 0048, phase 19) a backup and a restore point are refused by the trigger of migration 0054 with KX013 and the target
// version as the detail; a restore of a cluster is not refused by the state; with the state none nothing is refused. (Written for the database; the mirror of the in-memory
// store says the same in TestABackupIsRefusedWhileTheClusterIsMixed of internal/task.)
func TestABackupIsRefusedByTheTriggerWhileTheClusterIsMixed(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'mixed', target = '1.2.3', started_at = now()`); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"backup.run", "backup.restorepoint"} {
		_, err := insertTask(ctx, e.sys, kind, task.Pending, kind, `{}`)
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "KX013" || pe.Detail != "1.2.3" {
			t.Errorf("%s while mixed: %v", kind, err)
		}
	}
	for i, kind := range []string{"backup.expire", "backup.restore.cluster"} {
		if i == 1 {
			if _, err := e.sys.Exec(ctx, `DELETE FROM kingres_cp.task WHERE kind = 'backup.expire'`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := insertTask(ctx, e.sys, kind, task.Pending, kind, `{}`); err != nil {
			t.Errorf("%s while mixed: %v", kind, err)
		}
	}
	if _, err := e.sys.Exec(ctx, `DELETE FROM kingres_cp.task; UPDATE kingres_cp.cluster_upgrade_state SET state = 'none', target = NULL, started_at = NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := insertTask(ctx, e.sys, "backup.run", task.Pending, "x", `{}`); err != nil {
		t.Errorf("a backup with the state none: %v", err)
	}
}
