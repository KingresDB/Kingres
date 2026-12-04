// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// Phase 16, section 4.5: the JIT settings that change how queries run can be set at every level; the ones that write files or register code with a
// debugger are developer options; the provider and the keytab are not settable.
func TestJitAndKeytabSettings(t *testing.T) {
	for _, name := range []string{"jit", "jit_above_cost", "jit_inline_above_cost", "jit_optimize_above_cost", "jit_expressions", "jit_tuple_deforming"} {
		if c := Classify(Setting{Name: name, VarType: "real", Context: "user", Category: "Query Tuning / Planner Cost Constants"}, false); c.Kind != KindSettable {
			t.Errorf("%s must be settable: %+v", name, c)
		}
	}
	for _, name := range []string{"jit_debugging_support", "jit_dump_bitcode", "jit_profiling_support"} {
		for _, cat := range []string{"Developer Options", ""} {
			c := Classify(Setting{Name: name, VarType: "bool", Context: "user", Category: cat}, true)
			if c.Kind != KindRefused || c.Reason.Code != instance.ReasonDeveloper {
				t.Errorf("%s (%q) must be refused as a developer option: %+v", name, cat, c)
			}
		}
	}
	if c := Classify(Setting{Name: "jit_provider", VarType: "string", Context: "postmaster"}, true); c.Kind == KindSettable {
		t.Errorf("jit_provider loads code: %+v", c)
	}
	if c := Classify(Setting{Name: "krb_server_keyfile", VarType: "string", Context: "sighup"}, true); c.Kind != KindManaged {
		t.Errorf("the keytab path is managed: %+v", c)
	}
}
