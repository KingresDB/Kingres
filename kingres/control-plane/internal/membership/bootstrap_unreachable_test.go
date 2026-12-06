// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// Issue 64, the other side: adding a server whose internal API is off says what to set, in the same 503 as before (no new code or shape).
func TestAddingAServerWithNoInternalAPISaysWhatToSet(t *testing.T) {
	err := fmt.Errorf("%w: 10.0.0.9:8092: dial tcp 10.0.0.9:8092: %w", peerclient.ErrUnreachable, syscall.ECONNREFUSED)
	got := (&Manager{}).bootstrapProblem(err, "10.0.0.9:8091", "contacting the new server")
	var p *problem.Problem
	if !errors.As(got, &p) || p.Code != problem.ServiceUnavailable {
		t.Fatalf("answer %v", got)
	}
	for _, w := range []string{"10.0.0.9:8091", "nothing listens on 10.0.0.9:8092", "KINGRES_INTERNAL_LISTEN"} {
		if !strings.Contains(p.Detail, w) {
			t.Errorf("%q does not contain %q", p.Detail, w)
		}
	}
}
