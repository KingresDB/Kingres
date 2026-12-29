// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// What PostgreSQL holds after ALTER DATABASE ... SET compares equal to what was given, so the leader's loop does not write
// a stored value again and again.
func TestStoredDatabaseValueComparesEqualToWhatPostgreSQLHolds(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	ctx := context.Background()
	c := pgtest.Start(t, nil).Connect(t, "postgres")
	for _, v := range []struct{ name, value string }{
		{"application_name", `my "app"`}, {"application_name", "my app"}, {"work_mem", "7MB"}, {"work_mem", " 7 MB"}, {"DateStyle", "ISO, DMY"}, {"TimeZone", "Europe/Berlin"},
	} {
		var stmt string
		if err := c.QueryRow(ctx, "SELECT pg_catalog.format('ALTER DATABASE postgres SET %I TO %L', $1::text, $2::text)", v.name, v.value).Scan(&stmt); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(ctx, stmt); err != nil {
			t.Errorf("%s: %v", stmt, err)
			continue
		}
		name := strings.ToLower(v.name)
		got, set := databaseValues(ctx, c, []string{"postgres"}, []string{name})["postgres"][name]
		if !set || got != v.value {
			t.Errorf("%s: PostgreSQL holds %q (set %v) for %q", v.name, got, set, v.value)
		}
	}
}
