// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"testing"
	"time"
)

// A declaration is never shortened by a later call, only taken back; a call says whether it made one.
func TestStandbysGoneKeepsTheLaterExpiry(t *testing.T) {
	a, _ := freezeAgent()
	if !a.StandbysGone("x", 5*time.Minute, false) {
		t.Fatal("the first call makes the declaration")
	}
	long := a.gone["x"]
	if a.StandbysGone("x", time.Minute, false) || a.gone["x"] != long {
		t.Fatalf("the shorter call made or shortened a declaration: %v %v", a.gone["x"], long)
	}
	a.StandbysGone("x", 0, true)
	if a.goneServers()["x"] || !a.StandbysGone("x", time.Minute, false) {
		t.Fatal("taken back, then made again")
	}
}
