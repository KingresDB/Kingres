// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package schedule

import (
	"fmt"
	"testing"
)

func TestASkipIsRecordedWithItsOwnText(t *testing.T) {
	err := fmt.Errorf("starting: %w", &Skip{Reason: "skipped: nothing to do here"})
	if got := skipReason(err); got != "skipped: nothing to do here" {
		t.Fatalf("%q", got)
	}
}
