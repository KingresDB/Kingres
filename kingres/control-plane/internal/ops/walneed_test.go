// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/walallowance"
)

// The size that a WAL move checks takes the allowance of backup per instance while backup is on (design 9.4a), and nothing while it is off.
func TestWalNeedTakesTheAllowanceOfBackup(t *testing.T) {
	in := []walMoveInstance{{ID: 2, Role: "standby", Group: 1}, {ID: 3, Role: "primary", Group: 2}}
	base := walNeed(in, map[int]bool{}, nil)
	if got := walNeed(in, map[int]bool{}, walallowance.Func(false, 64)); got != base {
		t.Fatalf("off: %d, want %d", got, base)
	}
	if got := walNeed(in, map[int]bool{}, walallowance.Func(true, 64)); got != base+2<<30 {
		t.Fatalf("on: %d, want %d", got, base+2<<30)
	}
}
