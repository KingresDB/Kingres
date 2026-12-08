// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradestore

import "testing"

// The packages of the Debian targets (ADR 0076) are found by the platform key that a node detects from /etc/os-release (upgradepeer.PlatformFromOSRelease): deb12-amd64 and
// deb13-amd64 next to deb-amd64 (Ubuntu). A set is found only under its own platform, and a platform with no set is an error, not another platform's files.
func TestFilesFindsTheDebianTargets(t *testing.T) {
	m := Manifest{Packages: map[string]map[string]ManifestPlatform{"pg18": {
		"deb-amd64":   {Main: "kingres_0.5.0+pg18-1_amd64.deb"},
		"deb12-amd64": {Main: "kingres_0.5.0+pg18-1+deb12_amd64.deb", Optional: []string{"kingres-jit_0.5.0+pg18-1+deb12_amd64.deb"}},
		"deb13-amd64": {Main: "kingres_0.5.0+pg18-1+deb13_amd64.deb"},
	}}}
	for plat, want := range map[string]string{
		"deb-amd64":   "kingres_0.5.0+pg18-1_amd64.deb",
		"deb12-amd64": "kingres_0.5.0+pg18-1+deb12_amd64.deb",
		"deb13-amd64": "kingres_0.5.0+pg18-1+deb13_amd64.deb",
	} {
		files, err := m.Files(18, plat)
		if err != nil || len(files) == 0 || files[0] != want {
			t.Errorf("%s: %v %v, want the main package %s", plat, files, err, want)
		}
	}
	if files, _ := m.Files(18, "deb12-amd64"); len(files) != 2 || files[1] != "kingres-jit_0.5.0+pg18-1+deb12_amd64.deb" {
		t.Errorf("the optional package of deb12 is not taken with the main one: %v", files)
	}
	if _, err := m.Files(19, "deb12-amd64"); err == nil {
		t.Error("a major with no packages was found")
	}
	if _, err := m.Files(18, "deb11-amd64"); err == nil {
		t.Error("a platform with no set was found")
	}
}
