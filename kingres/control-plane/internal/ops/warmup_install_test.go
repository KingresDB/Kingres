// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The codes of the server side of the install become the problem codes of the contract; any other failure is a plain error.
func TestInstallProblemMapsTheCodes(t *testing.T) {
	var ee *extError
	if err := installProblem("s1", "extension_untrusted", "the schema is not trusted"); !errors.As(err, &ee) || ee.code != problem.ExtensionUntrusted {
		t.Errorf("untrusted: %v", err)
	}
	if err := installProblem("s1", "extension_missing", "no package"); !errors.As(err, &ee) || ee.code != problem.ExtensionMissing {
		t.Errorf("missing: %v", err)
	}
	if err := installProblem("s1", "failed", "boom"); errors.As(err, &ee) {
		t.Errorf("a plain failure became a coded one: %v", err)
	}
}
