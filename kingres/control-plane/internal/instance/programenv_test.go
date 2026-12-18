// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"slices"
	"testing"
)

func TestProgramsWhoseTextIsMatchedIgnoreTheLocaleOfTheServer(t *testing.T) {
	env := map[string]string{"PATH": "/usr/bin", "LANG": "de_DE.UTF-8", "LC_ALL": "de_DE.UTF-8", "HOME": "/h"}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	for _, prog := range []string{"pg_rewind", "pg_controldata"} {
		got := programEnv(prog, "/pg/bin", lookup)
		if !slices.Contains(got, "LC_ALL=C") || slices.Contains(got, "LC_ALL=de_DE.UTF-8") {
			t.Errorf("%s: LC_ALL must be C, got %v", prog, got)
		}
		if !slices.Contains(got, "LC_MESSAGES=C") {
			t.Errorf("%s: LC_MESSAGES=C missing: %v", prog, got)
		}
	}
	// initdb takes the locale of the cluster from LC_ALL: it stays.
	got := programEnv("initdb", "/pg/bin", lookup)
	if !slices.Contains(got, "LC_ALL=de_DE.UTF-8") || slices.Contains(got, "LC_ALL=C") {
		t.Errorf("initdb must keep LC_ALL: %v", got)
	}
}
