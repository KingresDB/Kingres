// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package transferconn

import (
	"net/netip"
	"os"
)

// testAllowLoopbackEnv, when it is "1", lets every guard connect to a loopback address, so that a cluster test can play the other server of a push with a PostgreSQL
// server on the same machine. The hook exists only in a binary built with the tag kingres_testhooks (run-integration.ps1 builds the kingresd of the cluster tests that
// way; a release never does).
const testAllowLoopbackEnv = "KINGRES_TEST_LIVE_ALLOW_LOOPBACK"

func init() {
	if os.Getenv(testAllowLoopbackEnv) == "1" {
		testAllow = func(a netip.Addr) bool { return a.Unmap().IsLoopback() }
	}
}
