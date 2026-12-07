// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import "testing"

// TestTestEnvReturnsACopyOfWhatWasAdded: TestEnv gives a program started outside the manager the settings that AddTestEnv
// put in, empty names and values are not added, and changing the answer changes nothing in the store.
func TestTestEnvReturnsACopyOfWhatWasAdded(t *testing.T) {
	testEnvMu.Lock()
	saved := testEnv
	testEnv = nil
	testEnvMu.Unlock()
	t.Cleanup(func() {
		testEnvMu.Lock()
		testEnv = saved
		testEnvMu.Unlock()
	})

	if got := TestEnv(); len(got) != 0 {
		t.Fatalf("a product build has no test environment, got %v", got)
	}
	AddTestEnv("KINGRES_X", "1")
	AddTestEnv("", "ignored")
	AddTestEnv("KINGRES_Y", "")
	got := TestEnv()
	if len(got) != 1 || got[0] != "KINGRES_X=1" {
		t.Fatalf("TestEnv = %v, want [KINGRES_X=1]", got)
	}
	got[0] = "changed"
	if again := TestEnv(); again[0] != "KINGRES_X=1" {
		t.Fatalf("the answer of TestEnv shares memory with the store: %v", again)
	}
}
