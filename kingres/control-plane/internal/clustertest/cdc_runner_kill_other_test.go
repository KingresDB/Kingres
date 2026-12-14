// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package clustertest_test

import "testing"

// killRunners stops the CDC runners of one trial; the cluster tests run on Linux only, so elsewhere the trial is skipped.
func killRunners(t *testing.T, stateDir string) int {
	t.Skip("the CDC runner kill step needs Linux")
	return 0
}
