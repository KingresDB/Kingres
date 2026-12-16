// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"strings"
	"testing"
)

// --force of the rebalance commands lifts the group_degraded refusal and nothing else (the contract says so); the help must not promise more.
func TestRebalanceForceHelpNamesWhatItLifts(t *testing.T) {
	for _, sub := range []string{"plan", "start"} {
		e := newEnv(t, newFake(t, nil))
		code, out, errs := e.run("rebalance", sub, "--help")
		text := out + errs
		if code != ExitOK || !strings.Contains(text, "group_degraded") || strings.Contains(text, "looks balanced") {
			t.Errorf("rebalance %s --help (exit %d): %s", sub, code, text)
		}
	}
}
