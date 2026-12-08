// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-backup is the helper that PostgreSQL calls as the archive_command (push) and, for a restore, as the restore_command (fetch). It has no network
// input and takes no text of a user: the repository, the lineage and the state come from the state file that kingresd wrote for the instance. See package
// internal/backup/archive and the design (backup-restore-phase22.md, section 9.2).
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	h := &archive.Helper{Stderr: os.Stderr}
	code := h.Main(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}
