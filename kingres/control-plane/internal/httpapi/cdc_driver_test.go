// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func TestAChangedDriverWaitsForItsAcknowledgement(t *testing.T) {
	cases := []struct {
		name     string
		recorded string
		servers  map[string]string
		acked    map[string]bool
		record   string
		refused  bool
	}{
		{"no driver reported", "", map[string]string{}, nil, "", false},
		{"first start records the one digest", "", map[string]string{"a": "d1", "b": "d1"}, nil, "d1", false},
		{"first start with servers that differ records nothing", "", map[string]string{"a": "d1", "b": "d2"}, nil, "", false},
		{"the same driver", "d1", map[string]string{"a": "d1", "b": "d1"}, nil, "", false},
		{"a changed driver is refused", "d1", map[string]string{"a": "d1", "b": "d2"}, nil, "", true},
		{"an acknowledged driver on some servers is let through", "d1", map[string]string{"a": "d1", "b": "d2"}, map[string]bool{"d2": true}, "", false},
		{"an acknowledged driver on every server becomes the record", "d1", map[string]string{"a": "d2", "b": "d2"}, map[string]bool{"d2": true}, "d2", false},
		{"another acknowledgement does not cover a new digest", "d1", map[string]string{"a": "d3"}, map[string]bool{"d2": true}, "", true},
	}
	for _, c := range cases {
		d := decideDriver("oracle", c.recorded, c.servers, c.acked)
		if d.record != c.record {
			t.Errorf("%s: record %q, want %q", c.name, d.record, c.record)
		}
		if (d.refusal != nil) != c.refused {
			t.Fatalf("%s: refusal %v, want refused=%v", c.name, d.refusal, c.refused)
		}
		if d.refusal != nil {
			if d.refusal.Code != problem.DriverChanged || d.refusal.Status != 409 {
				t.Errorf("%s: answer %s %d, want driver_changed 409", c.name, d.refusal.Code, d.refusal.Status)
			}
			if !strings.Contains(d.refusal.Detail, "confirmCdcDriver") {
				t.Errorf("%s: the detail does not name the way out: %s", c.name, d.refusal.Detail)
			}
		}
	}
}
