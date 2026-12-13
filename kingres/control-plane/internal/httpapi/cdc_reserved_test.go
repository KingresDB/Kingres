// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func TestMirrorTablesRefuseTheControlSchemas(t *testing.T) {
	for _, s := range []string{"kingres_mirror", "KINGRES_CP", "kingres", "pg_catalog", "pg_temp_3", "information_schema"} {
		if _, err := tableInputs([]api.CdcMirrorTableSpec{{SourceSchema: "app", SourceTable: "t", TargetSchema: s}}, "folded"); err == nil {
			t.Errorf("%s is refused", s)
		}
	}
	// a source schema of that name lands in the same place unless a target schema is named
	if _, err := tableInputs([]api.CdcMirrorTableSpec{{SourceSchema: "Kingres_Data", SourceTable: "t"}}, "folded"); err == nil {
		t.Error("the folded source schema is reserved too")
	}
	if _, err := tableInputs([]api.CdcMirrorTableSpec{{SourceSchema: "kingres_data", SourceTable: "t", TargetSchema: "data"}}, "folded"); err != nil {
		t.Errorf("a named target is allowed: %v", err)
	}
	if _, err := tableInputs([]api.CdcMirrorTableSpec{{SourceSchema: "app", SourceTable: "t"}}, "folded"); err != nil {
		t.Error(err)
	}
}
