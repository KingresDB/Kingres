// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"strings"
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

func TestOpenAlertCountsAreShownPerSeverityWithAPartialMarker(t *testing.T) {
	dec := func(s string) any {
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for in, want := range map[string]string{
		`{"critical":1,"warning":2,"info":0}`: "critical 1, warning 2, info 0",
		`{"critical":0,"warning":0,"info":0,"partial":true,"missingServers":[{"serverId":"s3","reason":"timeout"},{"serverId":"s4","reason":"refused"}]}`: "critical 0, warning 0, info 0 (partial: no count from s3, s4)",
		`{"critical":1,"warning":0,"info":0,"partial":true}`:  "critical 1, warning 0, info 0 (partial: the count of a server is missing)",
		`{"critical":1,"warning":0,"info":0,"partial":false}`: "critical 1, warning 0, info 0",
		// A server before 0.53.0 answers a plain 0: shown as it is.
		`0`: "0",
	} {
		if got := cell(dec(in), "alerts"); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}
