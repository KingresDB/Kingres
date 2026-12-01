// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package cluster

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// Every name of DangerousPredefinedRoles is a role of the server (a predefined role of PostgreSQL 18 and 19): a name that is
// not one (pg_read_server_logs was in the list once) would only look like protection.
func TestDangerousPredefinedRolesAreRolesOfTheServer(t *testing.T) {
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	for _, r := range DangerousPredefinedRoles {
		var n int
		if err := c.QueryRow(context.Background(), `SELECT count(*) FROM pg_catalog.pg_roles WHERE rolname = $1 AND oid < 16384`, r).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("%s is not a predefined role of PostgreSQL %d", r, pgtest.Major(t, c))
		}
	}
	if len(DangerousPredefinedRoles) != 3 {
		t.Errorf("the dangerous predefined roles are pg_execute_server_program, pg_read_server_files and pg_write_server_files: %v", DangerousPredefinedRoles)
	}
}
