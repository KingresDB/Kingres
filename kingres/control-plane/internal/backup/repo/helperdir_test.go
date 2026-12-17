// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRepositoryOverlapsHelperDir(t *testing.T) {
	const data = "/var/lib/kingres"
	for _, tc := range []struct {
		dir  string
		want bool
	}{
		{"/var/lib/kingres/backup", true},      // the helper directory itself (a share mounted there)
		{"/var/lib/kingres/backup/repo", true}, // below it
		{"/var/lib/kingres", true},             // contains it
		{"/var/lib", true},                     // contains it
		{"/var/lib/kingres/repo", false},
		{"/var/lib/kingres/backups", false}, // a sibling with the same prefix
		{"/var/lib/kingres/instances", false},
		{"/mnt/backups", false},
	} {
		if got := OverlapsHelperDir(data, tc.dir); got != tc.want {
			t.Errorf("OverlapsHelperDir(%q, %q) = %v, want %v", data, tc.dir, got, tc.want)
		}
	}
}

// A link below the data directory that leads into <data>/backup (or to a parent of it) does not hide the overlap, and a directory that does not exist yet is
// judged by the links of its nearest existing ancestor (review of pull request #93).
func TestOverlapsHelperDirSeesThroughSymbolicLinks(t *testing.T) {
	data := t.TempDir()
	if err := os.MkdirAll(filepath.Join(data, HelperDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(data, "repos"), 0o755); err != nil {
		t.Fatal(err)
	}
	toHelper := filepath.Join(data, "repos", "x")
	if err := os.Symlink(filepath.Join(data, HelperDirName), toHelper); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	toData := filepath.Join(data, "repos", "up")
	if err := os.Symlink(data, toData); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	for _, tc := range []struct {
		name, dir string
		want      bool
	}{
		{"link to the helper directory", toHelper, true},
		{"below a link to the helper directory, not yet made", filepath.Join(toHelper, "new"), true},
		{"link to the data directory", toData, true},
		{"a plain directory", filepath.Join(data, "repos", "plain"), false},
	} {
		if got := OverlapsHelperDir(data, tc.dir); got != tc.want {
			t.Errorf("%s: OverlapsHelperDir = %v, want %v", tc.name, got, tc.want)
		}
	}
	// the store refuses the resolved root as well
	if _, err := NewDirStore(toHelper, DirOptions{Base: data}); !errors.Is(err, ErrOverlapsHelper) {
		t.Fatalf("NewDirStore on a link into the helper directory: %v", err)
	}
	if _, err := NewDirStore(filepath.Join(data, "repos"), DirOptions{Base: data}); err != nil {
		t.Fatalf("a plain directory: %v", err)
	}
}
