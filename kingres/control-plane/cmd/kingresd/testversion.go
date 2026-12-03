// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import "github.com/KingresDB/Kingres/kingres/control-plane/internal/config"

// effectiveVersion is the version that the server reports: the one a test gave it with -test-version, else the one of the build.
func effectiveVersion(built string, cfg config.Config) string {
	if cfg.TestVersion != "" {
		return cfg.TestVersion
	}
	return built
}
