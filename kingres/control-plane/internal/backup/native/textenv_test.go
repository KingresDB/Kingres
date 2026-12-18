// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"strings"
	"testing"
)

// The programs whose output the restore check matches run with LC_ALL=C even when the server has another LC_ALL.
func TestTheProgramsWhoseTextIsMatchedRunWithLCALLC(t *testing.T) {
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	env := textEnv()
	last := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		last[k] = v
	}
	if last["LC_ALL"] != "C" || last["LC_MESSAGES"] != "C" {
		t.Fatalf("LC_ALL=%q LC_MESSAGES=%q, want C and C", last["LC_ALL"], last["LC_MESSAGES"])
	}
}
