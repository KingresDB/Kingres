// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// upgradeFreeSource is where the upgrade reads the free space of a volume. In the build of the cluster tests (the tag kingres_testhooks, which a release is never built with) a
// test can make a volume look as full as it wants: the file <data-dir>/upgrade/free-bytes holds the number of bytes that are free, and while it exists it replaces the answer of
// the volume of the store, the uploads and the status that the leader reads (the same file is read by the test helper for its own checks). Without the file the answer is the
// volume's own.
func upgradeFreeSource(dataDir string) func(path string) (int64, bool) {
	file := filepath.Join(dataDir, "upgrade", "free-bytes")
	return func(path string) (int64, bool) {
		if b, err := os.ReadFile(file); err == nil {
			if n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil && n >= 0 {
				return n, true
			}
		}
		return upgradestore.FreeBytes(path)
	}
}
