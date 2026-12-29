// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"strings"
	"testing"
)

func TestOutstandingTextNamesOnlySupersededChanges(t *testing.T) {
	got := outstandingText(map[string]any{"changes": []any{
		map[string]any{"changeId": "7", "supersededBy": nil},
		map[string]any{"changeId": "8"},
		map[string]any{"changeId": "9", "supersededBy": "11"},
	}})
	if got != "change 9 is superseded by change 11" {
		t.Errorf("%q", got)
	}
	if strings.Contains(outstandingText(map[string]any{"changes": []any{map[string]any{"changeId": "7", "supersededBy": nil}}}), "superseded") {
		t.Error("a change that is not superseded is called superseded")
	}
}

func TestAssessmentOptionThatWeakensNothingKnown(t *testing.T) {
	var b strings.Builder
	renderAssessment(&b, map[string]any{"tables": []any{map[string]any{"table": "t", "alternatives": []any{
		map[string]any{"kind": "referenceTable", "preservesGuarantees": false, "weakens": []any{}, "description": "d"}}}}})
	if out := b.String(); strings.Contains(out, "WEAKENS") || !strings.Contains(out, "needs a manual review") {
		t.Errorf("%s", out)
	}
}
