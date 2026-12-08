// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"os"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// The archive helper meets the same rule as kingresd (see cmd/kingresd/testbackupbase.go):
// KINGRES_TEST_BACKUP_BASE names the one directory below which a repository is also allowed. Only a build with the tag kingres_testhooks has this code.
func init() {
	repo.AllowExtraBase(os.Getenv("KINGRES_TEST_BACKUP_BASE"))
}
