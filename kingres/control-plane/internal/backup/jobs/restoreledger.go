// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreledger"
)

// LedgerHooks is implemented by hooks that can read the ledger chains after a restore (design 16). A restore whose hooks do not implement it still ends, and its
// report says that the chains were not read (the note about the publisher stays).
type LedgerHooks interface {
	restoreledger.Source
}

// ledgerOf reads the chains through the hooks, when they can, and returns the ledger part of the report and the lines for its notes. It never fails: a restore past its
// point of no return must finish, and what cannot be read is said in the report.
func ledgerOf(ctx context.Context, hooks any) (*restoreledger.Report, []string) {
	src, ok := hooks.(LedgerHooks)
	if !ok || src == nil {
		return nil, nil
	}
	rep := restoreledger.Read(ctx, src)
	return &rep, rep.Lines()
}
