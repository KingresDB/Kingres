// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import "sync"

// The PostgreSQL programs run with a clean environment (Manager.run). The test builds of kingresd (the tag kingres_testhooks) pass a few variables through with
// AddTestEnv, so that a program that PostgreSQL itself starts (the archive and restore commands of backup, which are the helper kingres-backup) sees the same test
// settings as kingresd. The product never calls it, and a build without the tag has no code that does.
var (
	testEnvMu sync.Mutex
	testEnv   []string
)

// AddTestEnv adds name=value to the environment of every program the manager runs (cluster tests only).
func AddTestEnv(name, value string) {
	if name == "" || value == "" {
		return
	}
	testEnvMu.Lock()
	testEnv = append(testEnv, name+"="+value)
	testEnvMu.Unlock()
}

// TestEnv returns what AddTestEnv added (empty in the product), for a program that kingresd starts itself outside the manager and that PostgreSQL then lets run the restore command.
func TestEnv() []string { return testEnvList() }

func testEnvList() []string {
	testEnvMu.Lock()
	defer testEnvMu.Unlock()
	return append([]string(nil), testEnv...)
}
