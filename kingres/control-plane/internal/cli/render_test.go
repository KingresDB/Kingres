// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"testing"
)

func TestPercentIsShownWithoutDecimals(t *testing.T) {
	for in, want := range map[string]string{"40": "40%", "11.11111111111111": "11%", "22.6": "23%", "100": "100%", "0": "0%"} {
		if got := cell(json.Number(in), "pct"); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	if cell(nil, "pct") != "-" {
		t.Error("null is not -")
	}
}
