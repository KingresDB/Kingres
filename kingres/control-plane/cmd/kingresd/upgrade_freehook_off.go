// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !kingres_testhooks

package main

import "github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"

// upgradeFreeSource is where the upgrade reads the free space of a volume: the volume's own answer, always (the file that the build of the cluster tests reads does not exist
// here).
func upgradeFreeSource(string) func(path string) (int64, bool) { return upgradestore.FreeBytes }
