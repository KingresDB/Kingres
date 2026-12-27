// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"slices"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contracttest"
)

// Every warm-up operation that needs a part answers 409 warmup_disabled while that part is off, so the contract must declare the 409.
func TestWarmupOperationsDeclareTheSwitchedOffAnswer(t *testing.T) {
	doc := contracttest.Load(t)
	seen := 0
	for _, op := range doc.Operations {
		if _, gated := warmupPart[op.ID]; !gated {
			continue
		}
		seen++
		if !slices.Contains(op.Responses, "409") {
			t.Errorf("%s (%s %s) is refused while its part is off and declares no 409: %v", op.ID, op.Method, op.Path, op.Responses)
		}
	}
	if seen != len(warmupPart) {
		t.Errorf("%d of %d gated operations are in the contract", seen, len(warmupPart))
	}
}
