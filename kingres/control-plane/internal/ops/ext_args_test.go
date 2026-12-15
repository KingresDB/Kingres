// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The version and the schema of an extension request are bounded as the contract says (version 64, schema 63 and a schema name), by the install, the update and
// the plan of the switch alike.
func TestCheckExtensionArgs(t *testing.T) {
	for _, tc := range []struct {
		version, schema, field string
	}{
		{"", "", ""},
		{"1.6", "public", ""},
		{strings.Repeat("v", 64), strings.Repeat("s", 63), ""},
		{strings.Repeat("v", 65), "", "/version"},
		{"", strings.Repeat("s", 64), "/schema"},
		{"", "bad schema!", "/schema"},
		{"", "Upper", "/schema"},
	} {
		err := checkExtensionArgs(tc.version, tc.schema)
		if tc.field == "" {
			if err != nil {
				t.Errorf("(%q, %q): %v, want none", tc.version, tc.schema, err)
			}
			continue
		}
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.ValidationFailed || len(p.Errors) != 1 || p.Errors[0].Field != tc.field {
			t.Errorf("(%q, %q): %v, want validation_failed on %s", tc.version, tc.schema, err, tc.field)
		}
	}
}
