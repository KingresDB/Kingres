// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"os"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// The cluster tests of backup and restore share one repository directory between servers that run on one machine and have data directories of their own:
// KINGRES_TEST_BACKUP_BASE names the one directory below which a repository is also allowed. Only a build with the tag kingres_testhooks has this code.
func init() {
	repo.AllowExtraBase(os.Getenv("KINGRES_TEST_BACKUP_BASE"))
}
