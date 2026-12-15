// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package config

import (
	"os"
	"strings"
	"testing"
)

// TestEverySettingIsDocumented: the settings table is the one place that defines a setting of kingresd, and docs/guide/settings.md is what an operator reads. A setting
// that is added to the table without a line in the guide fails here; a setting marked "TESTS ONLY" is left out of the guide on purpose.
func TestEverySettingIsDocumented(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/guide/settings.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	for _, s := range settings {
		row := "| `-" + s.key + "` | `" + s.env + "` |"
		if strings.HasPrefix(s.usage, "TESTS ONLY") {
			if strings.Contains(doc, s.env) {
				t.Errorf("%s is for tests only and must not be listed for operators", s.env)
			}
			continue
		}
		if !strings.Contains(doc, row) {
			t.Errorf("docs/guide/settings.md has no row %q", row)
		}
	}
}
