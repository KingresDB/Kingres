// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !kingres_testhooks

package main

import "github.com/KingresDB/Kingres/kingres/control-plane/internal/githubrel"

// upgradeGitHub is the client of the releases: the client of production, always, with the hosts of GitHub (the environment that the build of the cluster tests reads has no
// effect here).
func upgradeGitHub() *githubrel.Client { return githubrel.New() }
