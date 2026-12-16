// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"testing"
)

// The same role on two servers is the same role although the control plane gave kingres_admin its ADMIN OPTION on one of them only (the grant is made on the server that
// took the request and is not replicated): the facts that two readings of a role are compared by leave out a membership that has neither INHERIT nor SET, and keep one that has.
func TestIntegrationTheAdministrationGrantIsNotAnAttributeOfARole(t *testing.T) {
	_, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	for _, s := range []string{
		`CREATE ROLE kingres_admin NOLOGIN`, `CREATE ROLE other_member NOLOGIN`,
		`CREATE ROLE own_a LOGIN`, `CREATE ROLE own_b LOGIN`,
		// own_a has the administration grant that the API makes, own_b (the same role on another server) does not
		`GRANT own_a TO kingres_admin WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	tokens := func(role string) string {
		t.Helper()
		var s string
		if err := c.QueryRow(ctx, `SELECT `+attrTokens+` FROM pg_catalog.pg_roles r WHERE r.rolname = $1`, role).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if a, b := tokens("own_a"), tokens("own_b"); a != b {
		t.Errorf("an ADMIN-only membership made the same role differ:\n%s\n%s", a, b)
	}
	// a membership that can act as the role is an attribute of it
	if _, err := c.Exec(ctx, `GRANT own_a TO other_member WITH INHERIT TRUE, SET FALSE`); err != nil {
		t.Fatal(err)
	}
	if a, b := tokens("own_a"), tokens("own_b"); a == b {
		t.Errorf("a membership with INHERIT must be an attribute of the role:\n%s", a)
	}
}
