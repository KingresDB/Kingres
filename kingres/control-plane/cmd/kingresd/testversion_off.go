// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !kingres_testhooks

package main

import "github.com/KingresDB/Kingres/kingres/control-plane/internal/config"

// effectiveVersion is the version of the build: a product build has no way to report another (the flag -test-version does not exist in it).
func effectiveVersion(built string, _ config.Config) string { return built }
