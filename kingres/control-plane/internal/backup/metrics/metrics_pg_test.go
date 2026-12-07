// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package metrics_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/metrics"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The series of design 23: absent while the feature is off, and with the values of the catalogue while it is on; a series that has no value yet is absent.
func TestTheMetricsOfBackupExistOnlyWhileTheFeatureIsOn(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(t.TempDir(), "restore-scratch")
	if err := os.MkdirAll(filepath.Join(scratch, "r-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratch, "r-1", "f"), make([]byte, 1234), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	text := func() string {
		t.Helper()
		var b bytes.Buffer
		if err := metrics.Write(ctx, &b, sys, scratch, "s1", now); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}

	if got := text(); got != "" {
		t.Fatalf("a cluster that never switched the feature on writes a series:\n%s", got)
	}
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	got := text()
	if strings.Contains(got, "last_complete") || strings.Contains(got, "last_verified") || strings.Contains(got, "restore_point_age") {
		t.Fatalf("a series without a value is written:\n%s", got)
	}
	for _, want := range []string{"kingres_backup_runs_failed_total 0", `kingres_backup_scratch_bytes{server="s1"} 1234`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}

	row, err := catalog.CreateRepository(ctx, sys, "main", "directory", json.RawMessage(`{"directory":"/x"}`), nil, "c1", "t")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(group int, sid, label, kind, state string, stored int64) {
		l, err := catalog.EnsureLineage(ctx, sys, row.ID, repo.Lineage{GroupID: group, SystemIdentifier: sid}, "t")
		if err != nil {
			t.Fatal(err)
		}
		rec := repo.BackupRecord{Lineage: repo.Lineage{GroupID: group, SystemIdentifier: sid}, Label: label, Kind: kind, PGMajor: 18, Timeline: 1, StoredBytes: stored, SizeBytes: stored, StartLSN: "0/1000000", EndLSN: "0/2000000"}
		if kind == repo.KindIncremental {
			rec.ParentLabel = "20261201T000000Z-F"
		}
		b, err := catalog.UpsertBackup(ctx, sys, l.ID, nil, rec, "t")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sys.Exec(ctx, `UPDATE kingres_cp.backup_backup SET state = $2::text, created_at = $3::timestamptz, verified_at = CASE WHEN $2::text = 'verified' THEN $3::timestamptz ELSE NULL END WHERE id = $1`, b.ID, state, now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	mk(0, "11", "20261201T000000Z-F", "full", "verified", 1000)
	mk(0, "11", "20261201T060000Z-I", "incremental", "complete", 200)
	mk(1, "22", "20261201T000000Z-F", "full", "complete", 3000)
	mk(1, "22", "20261130T000000Z-F", "full", "failed", 9999)
	if _, err := sys.Exec(ctx, `INSERT INTO kingres_cp.backup_run (trigger, kind, repository_id, state, actor) VALUES ('manual', 'full', $1, 'failed', 't'), ('manual', 'full', $1, 'partial', 't'), ('manual', 'full', $1, 'complete', 't')`, row.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.UpsertRestorePoint(ctx, sys, catalog.RestorePoint{Name: "rp", TakenAt: now.Add(-90 * time.Second), Trigger: "manual", State: "taken"}, "t"); err != nil {
		t.Fatal(err)
	}
	got = text()
	ts := now.Add(-time.Hour).Unix()
	for _, want := range []string{
		"# TYPE kingres_backup_last_complete_timestamp_seconds gauge",
		`kingres_backup_last_complete_timestamp_seconds{group="0"} ` + itoa(ts),
		`kingres_backup_last_complete_timestamp_seconds{group="1"} ` + itoa(ts),
		`kingres_backup_last_verified_timestamp_seconds{group="0"} ` + itoa(ts),
		`kingres_backup_bytes{repository="main",kind="full"} 4000`,
		`kingres_backup_bytes{repository="main",kind="incremental"} 200`,
		"kingres_backup_runs_failed_total 2",
		"kingres_backup_restore_point_age_seconds 90",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	// group 1 was never verified: its series is absent, not zero; a failed backup is not in the bytes
	if strings.Contains(got, `last_verified_timestamp_seconds{group="1"}`) || strings.Contains(got, "13999") {
		t.Errorf("a value that does not exist is written:\n%s", got)
	}
	// switched off again: nothing
	if err := catalog.SetEnabled(ctx, sys, false); err != nil {
		t.Fatal(err)
	}
	if got := text(); got != "" {
		t.Fatalf("a series after the switch-off:\n%s", got)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
