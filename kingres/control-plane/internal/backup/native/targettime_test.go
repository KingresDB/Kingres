// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
)

// recovery_target_time never gets a Z or a T (issue 71).
func TestTargetTimeLinesAreNormal(t *testing.T) {
	e := &Engine{}
	for in, want := range map[string]string{
		"2026-12-12T14:08:27Z":       "recovery_target_time = '2026-12-12 14:08:27+00:00'",
		"2026-12-12T14:08:27+00:00":  "recovery_target_time = '2026-12-12 14:08:27+00:00'",
		"2026-12-12 17:38:27+03:30":  "recovery_target_time = '2026-12-12 14:08:27+00:00'",
		"2026-12-12T14:08:27.25Z":    "recovery_target_time = '2026-12-12 14:08:27.25+00:00'",
		"2026-12-12 17:38:27+0330":   "recovery_target_time = '2026-12-12 14:08:27+00:00'",
		"2026-12-12 17:08:27+03":     "recovery_target_time = '2026-12-12 14:08:27+00:00'",
		"2026-12-12T10:08:27.5-0400": "recovery_target_time = '2026-12-12 14:08:27.5+00:00'",
	} {
		lines, err := e.targetLines(context.Background(), engine.Lineage{}, engine.RecoveryTarget{Kind: engine.TargetTime, Value: in}, "")
		if err != nil || lines[0] != want {
			t.Errorf("%q: %v %v, want %q", in, lines, err, want)
		}
	}
	if _, err := e.targetLines(context.Background(), engine.Lineage{}, engine.RecoveryTarget{Kind: engine.TargetTime, Value: "2026-12-12T14:08:27"}, ""); err == nil {
		t.Error("a time without a zone is refused")
	}
}
