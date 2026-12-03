// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"os"
	"path/filepath"
)

// upgradeHelperSocket is the socket of the helper of this server. In the build of the cluster tests (the tag kingres_testhooks, which a release is never built with) the
// directory of the sockets comes from KINGRES_TEST_UPGRADE_SOCKET_DIR and each server has the socket <host>.sock in it, so that several servers on one machine, which are not
// root, have a test helper each. The helper itself is the test binary of kingres/verifier/cmd/kingres-upgrade-helper-teststub.
func upgradeHelperSocket(host string) string {
	if dir := os.Getenv("KINGRES_TEST_UPGRADE_SOCKET_DIR"); dir != "" {
		return filepath.Join(dir, host+".sock")
	}
	return ""
}
