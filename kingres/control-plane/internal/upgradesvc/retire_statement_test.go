// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// RetireUpgradeKeyRequest.statement is at most 8192 characters; a longer one is refused as a statement that is not valid, before any key is read.
func TestRetireKeyRefusesAStatementOverItsLimit(t *testing.T) {
	fp := strings.Repeat("a", 64)
	_, err := (&Service{}).RetireKey(context.Background(), fp, strings.Repeat("x", 8193))
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.StatementInvalid {
		t.Fatalf("a statement of 8193 characters: %v", err)
	}
	// 8192 characters pass this check (the next step reads the keys, which this service has none of).
	func() {
		defer func() { _ = recover() }()
		_, err = (&Service{}).RetireKey(context.Background(), fp, strings.Repeat("x", 8192))
		if errors.As(err, &p) && p.Code == problem.StatementInvalid {
			t.Errorf("a statement of 8192 characters was refused: %v", err)
		}
	}()
}
