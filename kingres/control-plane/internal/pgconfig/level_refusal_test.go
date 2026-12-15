// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The pointer of a refusal in a config preview names the member that is wrong: a parameter that kingresd manages or that is refused is wrong in /changes/N/name, a level that the
// parameter cannot be set at is wrong in /changes/N/level, and an allowed level has no refusal. check() builds the pointer of every such problem with levelRefusal and prob.
func TestAManagedOrRefusedParameterIsPointedAtByItsName(t *testing.T) {
	managed := instance.ManagedNames()[0]
	for _, tc := range []struct {
		name         string
		meta         Setting
		hidden       bool
		level        string
		code, member string
	}{
		{"a managed parameter", Setting{Name: managed, VarType: "string", Context: "postmaster"}, false, LevelCluster, "config_parameter_managed", "/name"},
		{"a refused parameter", Setting{Name: "archive_command", VarType: "string", Context: "sighup"}, true, LevelCluster, "config_parameter_refused", "/name"},
		{"a level the parameter cannot be set at", Setting{Name: "TimeZone", VarType: "string", Context: "user"}, false, LevelServer, "config_level_not_allowed", "/level"},
		{"a level that is allowed", Setting{Name: "work_mem", VarType: "integer", Context: "user"}, false, LevelCluster, "", ""},
	} {
		ptr, code, _ := levelRefusal(tc.meta, Classify(tc.meta, tc.hidden), tc.level)
		if code != tc.code || ptr != tc.member {
			t.Errorf("%s: code %q pointer %q, want %q %q", tc.name, code, ptr, tc.code, tc.member)
		}
	}
	if got := prob(3, "/name", "config_parameter_managed", "x").Pointer; got != "/changes/3/name" {
		t.Errorf("the pointer of the problem of change 3: %q", got)
	}
}
