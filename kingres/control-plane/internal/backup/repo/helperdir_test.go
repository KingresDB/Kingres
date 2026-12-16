// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import "testing"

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
