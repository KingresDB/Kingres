// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package metrics_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/metrics"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The two numbers of the archive come from what the monitors of the servers reported: a group has the largest backlog of its instances and the newest success, a reading that
// is stale is not used, and a group whose archiver never succeeded has no time series.
func TestTheArchiveSeriesComeFromTheReportsOfTheServers(t *testing.T) {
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
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	text := func() string {
		t.Helper()
		var b bytes.Buffer
		if err := metrics.Write(ctx, &b, sys, t.TempDir(), "s1", now); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if got := text(); strings.Contains(got, "archive_behind") || strings.Contains(got, "archive_last_success") {
		t.Fatalf("a series of the archive without a report:\n%s", got)
	}
	t1, t2 := now.Add(-2*time.Minute).Unix(), now.Add(-30*time.Second).Unix()
	if err := catalog.SaveReading(ctx, sys, "s1", now, []restartcard.Item{
		{ServerID: "s1", Instance: 1, Group: 0, Role: "primary", BehindSegments: 3, LastSuccessUnix: t1},
		{ServerID: "s1", Instance: 2, Group: 1, Role: "primary", BehindSegments: 0},
	}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveReading(ctx, sys, "s2", now, []restartcard.Item{{ServerID: "s2", Instance: 101, Group: 0, Role: "standby", BehindSegments: 7, LastSuccessUnix: t2}}); err != nil {
		t.Fatal(err)
	}
	got := text()
	for _, want := range []string{
		"# TYPE kingres_backup_archive_behind_segments gauge",
		`kingres_backup_archive_behind_segments{group="0"} 7`,
		`kingres_backup_archive_behind_segments{group="1"} 0`,
		`kingres_backup_archive_last_success_timestamp_seconds{group="0"} ` + itoa(t2),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, `last_success_timestamp_seconds{group="1"}`) {
		t.Errorf("a group whose archiver never succeeded has a time:\n%s", got)
	}
	// a server that stopped reporting is not described by what it said last
	later := now.Add(catalog.ReadingStale + time.Minute)
	var b bytes.Buffer
	if err := metrics.Write(ctx, &b, sys, t.TempDir(), "s1", later); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "archive_behind") {
		t.Errorf("a stale reading is used:\n%s", b.String())
	}
}
