// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestClusterStatusAndSettingsPrintReasonsAndWarnings(t *testing.T) {
	var w bytes.Buffer
	renderClusterStatus(&w, map[string]any{"name": "prod", "health": "degraded", "healthReasons": []any{"shard group 0 (the map group): 1 of 2 standbys are streaming"}})
	for _, want := range []string{"degraded", "health reasons:", "1 of 2 standbys"} {
		if !strings.Contains(w.String(), want) {
			t.Errorf("%q not in %s", want, w.String())
		}
	}
	w.Reset()
	renderClusterStatus(&w, map[string]any{"health": "healthy"})
	if strings.Contains(w.String(), "health reasons") {
		t.Error(w.String())
	}
	w.Reset()
	renderClusterSettings(&w, map[string]any{"defaultReplicaCount": 2, "warnings": []any{"switch the escrow on"}})
	if !strings.Contains(w.String(), "warnings:\n  switch the escrow on") {
		t.Error(w.String())
	}
}
