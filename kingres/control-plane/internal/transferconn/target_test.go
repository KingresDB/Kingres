// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import "testing"

func TestTheSessionsOfTheTargetSetTheSettingsThatTheTextNeeds(t *testing.T) {
	for _, app := range []string{"kingres-transfer", "kingres-transfer-secret"} {
		p := sessionParams(app)
		if p["standard_conforming_strings"] != "on" || p["search_path"] != "pg_catalog" || p["statement_timeout"] == "" || p["application_name"] != app {
			t.Errorf("%v", p)
		}
	}
}
