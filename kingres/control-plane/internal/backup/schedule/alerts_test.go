// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package schedule_test

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
)

// A schedule is overdue after one and a half of its own period: an hourly one after ninety minutes, a daily one after thirty-six hours; a schedule that does not make
// backups, or is off, never is.
func TestAScheduleIsOverdueAfterOneAndAHalfPeriods(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	hourly := catalog.Schedule{Enabled: true, Cron: "0 * * * *", Timezone: "UTC", Kind: "incremental"}
	daily := catalog.Schedule{Enabled: true, Cron: "0 2 * * *", Timezone: "UTC", Kind: "full"}
	for _, tc := range []struct {
		name string
		s    catalog.Schedule
		ago  time.Duration
		want bool
	}{
		{"hourly, 80 minutes", hourly, 80 * time.Minute, false},
		{"hourly, 91 minutes", hourly, 91 * time.Minute, true},
		{"hourly, exactly 90 minutes", hourly, 90 * time.Minute, false},
		{"daily, 35 hours", daily, 35 * time.Hour, false},
		{"daily, 37 hours", daily, 37 * time.Hour, true},
	} {
		got, err := schedule.Overdue(tc.s, now.Add(-tc.ago), now)
		if err != nil || got != tc.want {
			t.Errorf("%s: %v %v, want %v", tc.name, got, err, tc.want)
		}
	}
	off := daily
	off.Enabled = false
	restorePoint := daily
	restorePoint.Kind = "restorePoint"
	expire := daily
	expire.Kind = "expire"
	for name, s := range map[string]catalog.Schedule{"off": off, "restore point": restorePoint, "expire": expire} {
		if got, err := schedule.Overdue(s, now.Add(-1000*time.Hour), now); err != nil || got {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if _, err := schedule.Overdue(catalog.Schedule{Enabled: true, Cron: "not a cron", Timezone: "UTC", Kind: "full"}, now.Add(-time.Hour), now); err == nil {
		t.Error("a schedule that cannot be read was taken for one that is on time")
	}
}

// noVerifiedBackup is off at 0; otherwise a lineage whose newest verification, or, never verified, whose first backup, is older than the days.
func TestNoVerifiedBackupIsOffUntilTheSettingIsAboveZero(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	old := now.Add(-40 * 24 * time.Hour)
	recent := now.Add(-3 * 24 * time.Hour)
	never := catalog.LineageVerification{FirstBackupAt: old}
	verifiedRecently := catalog.LineageVerification{FirstBackupAt: old, LastVerifiedAt: &recent}
	verifiedLongAgo := catalog.LineageVerification{FirstBackupAt: old, LastVerifiedAt: &old}
	young := catalog.LineageVerification{FirstBackupAt: recent}
	for _, tc := range []struct {
		name string
		v    catalog.LineageVerification
		days int
		want bool
	}{
		{"off", never, 0, false},
		{"never verified, first backup 40 days ago, 30 days", never, 30, true},
		{"never verified, first backup 40 days ago, 60 days", never, 60, false},
		{"verified 3 days ago, 30 days", verifiedRecently, 30, false},
		{"verified 40 days ago, 30 days", verifiedLongAgo, 30, true},
		{"never verified but only 3 days old, 30 days", young, 30, false},
	} {
		if got := schedule.NoVerifiedBackup(tc.v, tc.days, now); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
