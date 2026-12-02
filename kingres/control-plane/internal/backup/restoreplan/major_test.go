// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreplan

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

func withMajor(b repo.BackupRecord, major int) repo.BackupRecord {
	b.PGMajor = major
	return b
}

// A backup is restored by the PostgreSQL major that made it: a plan whose chain holds a backup of another major than the servers run is refused with
// engine_major_mismatch, naming the backup and the two majors; the same major, a backup that does not say its major, and a plan that was not told the major are not refused.
func TestABackupOfAnotherMajorIsRefused(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	plan := func(major int, backups ...repo.BackupRecord) error {
		in := f.inputs(tableReq(7), backups...)
		in.Point = point("rp-1", 8, 1, true)
		in.EngineMajor = major
		_, err := Build(context.Background(), in)
		return err
	}
	full := backup("full-a", "", 1, 1, 2, now.Add(-9*time.Hour))
	inc := backup("inc-b", "full-a", 1, 5, 6, now.Add(-5*time.Hour))

	err := plan(19, withMajor(full, 18), withMajor(inc, 18))
	if code(err) != CodeEngineMajorMismatch {
		t.Fatalf("a backup of 18 on servers of 19: %v", err)
	}
	if !strings.Contains(err.Error(), "PostgreSQL 18") || !strings.Contains(err.Error(), "PostgreSQL 19") || !strings.Contains(err.Error(), "full-a") {
		t.Fatalf("the text does not name the backup and the majors: %v", err)
	}
	// one backup of the chain of another major is enough (a chain is restored whole)
	if code(plan(19, withMajor(full, 19), withMajor(inc, 18))) != CodeEngineMajorMismatch {
		t.Fatal("an incremental backup of another major in the chain was accepted")
	}
	for name, e := range map[string]error{
		"the same major":                plan(18, withMajor(full, 18), withMajor(inc, 18)),
		"a backup with no major":        plan(18, full, inc),
		"servers whose major is unread": plan(0, withMajor(full, 18), withMajor(inc, 18)),
	} {
		if e != nil {
			t.Errorf("%s: %v", name, e)
		}
	}
}
