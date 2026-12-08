// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package tablerestore

import (
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

func rec(label string, finished time.Time) repo.BackupRecord {
	return repo.BackupRecord{Label: label, FinishedAt: finished}
}

// PickBackup chooses the newest complete backup that ended at or before a target time, the newest one for the targets that name no time, and refuses a time that no backup
// precedes (design 15.2). The backups are given oldest first, as the engine lists them.
func TestPickBackupTakesTheNewestBackupThatEndedByTheTarget(t *testing.T) {
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	recs := []repo.BackupRecord{rec("a", base), rec("b", base.Add(time.Hour)), rec("c", base.Add(2*time.Hour))}
	pick := func(kind, value string) (string, error) {
		r, err := PickBackup(recs, engine.RecoveryTarget{Kind: kind, Value: value})
		return r.Label, err
	}
	for _, c := range []struct {
		name, kind, value, want string
		fails                   bool
	}{
		{"immediate takes the newest", engine.TargetImmediate, "", "c", false},
		{"latest takes the newest", engine.TargetLatest, "", "c", false},
		{"a named point is decided by the caller: the newest", engine.TargetName, "kingres-rp-1", "c", false},
		{"between two backups: the older one", engine.TargetTime, "2026-12-01T11:30:00Z", "b", false},
		{"a space instead of the T", engine.TargetTime, "2026-12-01 11:30:00Z", "b", false},
		{"exactly when a backup ended: that backup", engine.TargetTime, "2026-12-01T11:00:00Z", "b", false},
		{"one second before it ended: the one before", engine.TargetTime, "2026-12-01T10:59:59Z", "a", false},
		{"after every backup: the newest", engine.TargetTime, "2026-12-02T00:00:00Z", "c", false},
		{"in another zone", engine.TargetTime, "2026-12-01T14:30:00+03:30", "b", false},
		{"before every backup", engine.TargetTime, "2026-12-01T09:59:59Z", "", true},
		{"a time that is not one", engine.TargetTime, "yesterday", "", true},
	} {
		got, err := pick(c.kind, c.value)
		if (err != nil) != c.fails || got != c.want {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
	if _, err := PickBackup(nil, engine.RecoveryTarget{Kind: engine.TargetImmediate}); err == nil {
		t.Error("a lineage with no backup gave a backup")
	}
}

// A table that was loaded with other rows than it had at the restore point is never handed over: not fewer, not more.
func TestACopyThatLoadedOtherRowsThanTheSourceHadIsRefused(t *testing.T) {
	from := Object{Schema: "public", Table: "orders"}
	if err := checkRows(from, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	if err := checkRows(from, 0, 0); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ source, loaded int64 }{{1000, 999}, {1000, 1001}, {1, 0}, {0, 1}} {
		err := checkRows(from, c.source, c.loaded)
		if err == nil || !strings.Contains(err.Error(), "orders") {
			t.Errorf("%d rows at the point and %d loaded: %v", c.source, c.loaded, err)
		}
	}
}
