// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// A restore-point step that took no point must not end as done (issue 69).
func TestPointStepResult(t *testing.T) {
	if err := pointStepResult(sectionPointAfter, pointDoc{State: "taken", Name: "rp1"}); err != nil {
		t.Fatalf("a taken point: %v", err)
	}
	for _, d := range []pointDoc{{State: "failed", Error: "could not connect to node"}, {State: "skipped", Note: "no sharding"}} {
		err := pointStepResult(sectionPointBefore, d)
		var se *task.SkipError
		if !errors.As(err, &se) {
			t.Fatalf("state %s: want a skip, got %v", d.State, err)
		}
		if !strings.Contains(se.Reason, firstNonEmpty(d.Error, d.Note)) {
			t.Errorf("the reason %q does not carry the error", se.Reason)
		}
	}
}

func TestNotBaseWarning(t *testing.T) {
	if notBaseWarning(pointDoc{State: "taken"}) != "" || notBaseWarning(pointDoc{State: "skipped"}) != "" {
		t.Error("a taken or skipped (no sharding) point gives no warning")
	}
	w := notBaseWarning(pointDoc{State: "failed", Error: "boom"})
	if !strings.Contains(w, "cannot be the base of a cluster restore") || !strings.Contains(w, "boom") {
		t.Errorf("warning %q", w)
	}
}
