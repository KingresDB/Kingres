// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package monitor

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// A read that reached its bound may be truncated: the count is marked partial. Below the bound it is complete.
func TestTallyBoundedMarksATruncatedCountPartial(t *testing.T) {
	three := []api.Alert{{Severity: "critical"}, {Severity: "warning"}, {Severity: "info"}}
	if got := tallyBounded(three, 4); got.Partial || got.Critical != 1 || got.Warning != 1 || got.Info != 1 {
		t.Errorf("below the bound: %+v", got)
	}
	if got := tallyBounded(three, 3); !got.Partial || got.Critical != 1 {
		t.Errorf("at the bound: %+v", got)
	}
	if maxOpenCounted < 1 {
		t.Fatal("bound")
	}
}
