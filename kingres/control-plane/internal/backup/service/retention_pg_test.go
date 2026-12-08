// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
)

// The retention policy of one repository (design 11.3): read with the defaults, replaced with the five numbers that a repository owns, validated, never touching the two that the
// settings own, and used by the expiry.
func TestTheRetentionPolicyOfARepositoryIsReadAndReplaced(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	if _, err := s.Retention(ctx, 1); !errors.Is(err, service.ErrDisabled) {
		t.Fatalf("while off: %v", err)
	}
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dataDir, "repo-ret")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "main", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true}, "t")
	if err != nil {
		t.Fatal(err)
	}
	id := r["id"].(int64)

	got, err := s.Retention(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got["fullCount"] != 2 || got["fullDays"] != 14 || got["incrementalPerFull"] != 6 || got["archiveDays"] != 0 || got["keepRestorePoints"] != 0 || got["keepVerifiedDays"] != 30 ||
		got["abandonedBranchDays"] != 14 || got["default"] != true {
		t.Fatalf("the default policy: %v", got)
	}
	if _, err := s.Retention(ctx, 999); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("a repository that does not exist: %v", err)
	}

	// the settings own two numbers; a change of the settings shows in the policy that has no row of its own and in the one that has
	if _, err := s.UpdateSettings(ctx, []byte(`{"retention":{"keepVerifiedDays":45}}`)); err != nil {
		t.Fatal(err)
	}
	set, err := s.SetRetention(ctx, id, service.RetentionRequest{FullCount: 4, FullDays: 30, IncrementalPerFull: 3, ArchiveDays: 7, KeepRestorePoints: 10}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if set["fullCount"] != 4 || set["fullDays"] != 30 || set["incrementalPerFull"] != 3 || set["archiveDays"] != 7 || set["keepRestorePoints"] != 10 || set["default"] != false || set["keepVerifiedDays"] != 45 {
		t.Fatalf("after the change: %v", set)
	}
	got, _ = s.Retention(ctx, id)
	if got["fullCount"] != 4 || got["default"] != false || got["keepVerifiedDays"] != 45 {
		t.Fatalf("read back: %v", got)
	}
	if _, err := s.UpdateSettings(ctx, []byte(`{"retention":{"keepVerifiedDays":60}}`)); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.Retention(ctx, id); got["keepVerifiedDays"] != 60 {
		t.Fatalf("the setting that the settings own is not the one of the row: %v", got)
	}
	// the policy that the expiry reads is this one
	p, err := catalog.GetRetention(ctx, sys, id)
	if err != nil || p.FullCount != 4 || p.IncrementalPerFull != 3 || p.ArchiveDays != 7 || p.KeepRestorePoints != 10 || p.KeepVerifiedDays != 60 {
		t.Fatalf("%+v %v", p, err)
	}

	// what is out of its range, or keeps no full backup, is refused and changes nothing
	var ve *service.ValidationError
	for name, req := range map[string]service.RetentionRequest{
		"no full backup kept":    {FullCount: 0, FullDays: 14, IncrementalPerFull: 6},
		"no days":                {FullCount: 2, FullDays: 0, IncrementalPerFull: 6},
		"a negative chain":       {FullCount: 2, FullDays: 14, IncrementalPerFull: -1},
		"too many fulls":         {FullCount: 1001, FullDays: 14, IncrementalPerFull: 6},
		"a negative archive":     {FullCount: 2, FullDays: 14, IncrementalPerFull: 6, ArchiveDays: -1},
		"negative restore pts":   {FullCount: 2, FullDays: 14, IncrementalPerFull: 6, KeepRestorePoints: -5},
		"too many days of fulls": {FullCount: 2, FullDays: 3651, IncrementalPerFull: 6},
	} {
		if _, err := s.SetRetention(ctx, id, req, "t"); !errors.As(err, &ve) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.SetRetention(ctx, 999, service.RetentionRequest{FullCount: 2, FullDays: 14, IncrementalPerFull: 6}, "t"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("a repository that does not exist: %v", err)
	}
	if got, _ = s.Retention(ctx, id); got["fullCount"] != 4 {
		t.Fatalf("a refused policy changed the one that was there: %v", got)
	}
	// the row holds the five numbers and not the two that the settings own
	var n int
	if err := sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.backup_retention WHERE repository_id = $1 AND policy ? 'keepVerifiedDays'`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the row holds a number of the settings: %d %v", n, err)
	}
	// a second change replaces the first
	if _, err := s.SetRetention(ctx, id, service.RetentionRequest{FullCount: 1, FullDays: 1, IncrementalPerFull: 0}, "t"); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.Retention(ctx, id); got["fullCount"] != 1 || got["incrementalPerFull"] != 0 || got["archiveDays"] != 0 {
		t.Fatalf("%v", got)
	}
}
