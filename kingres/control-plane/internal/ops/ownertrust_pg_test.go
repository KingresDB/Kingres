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

// An ADMIN-only membership that the control plane does not make (a member that is not an administrator) is compared across servers: it can grant the role to anyone,
// itself included, so a divergent one is a latent escalation path. The grants that createRole makes itself (kingres_admin, the creating administrator) are not compared
// (review of pull request #93).
func TestIntegrationAnAdminOnlyMembershipOfAnOrdinaryRoleIsAnAttribute(t *testing.T) {
	_, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	for _, s := range []string{
		`CREATE ROLE kingres_admin NOLOGIN`, `CREATE ROLE adm LOGIN IN ROLE kingres_admin`, `CREATE ROLE ordinary NOLOGIN`,
		`CREATE ROLE own_c LOGIN`, `CREATE ROLE own_d LOGIN`,
		// the grants that createRole makes, on one server only
		`GRANT own_c TO kingres_admin WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`,
		`GRANT own_c TO adm WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`,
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
	if a, b := tokens("own_c"), tokens("own_d"); a != b {
		t.Errorf("the grants of createRole made the same role differ:\n%s\n%s", a, b)
	}
	if _, err := c.Exec(ctx, `GRANT own_c TO ordinary WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`); err != nil {
		t.Fatal(err)
	}
	if a, b := tokens("own_c"), tokens("own_d"); a == b {
		t.Errorf("an ADMIN-only membership of an ordinary role must be an attribute of the role:\n%s", a)
	}
}

// An ADMIN-only grant of a role that createRole does not make (a predefined role such as pg_execute_server_program, a superuser, a cluster role) to an administrator
// is compared across servers like any other: it can grant the role to the administrator itself, so a divergent one is reported (review of pull request #93, M3).
func TestIntegrationAnAdminOnlyGrantOfAForeignPrivilegedRoleToAnAdministratorIsAnAttribute(t *testing.T) {
	_, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	for _, s := range []string{
		`CREATE ROLE kingres_admin NOLOGIN`, `CREATE ROLE kingres_ops NOLOGIN`, `CREATE ROLE adm LOGIN IN ROLE kingres_admin`, `CREATE ROLE su_role NOLOGIN SUPERUSER`,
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
	for _, foreign := range []string{"pg_execute_server_program", "su_role", "kingres_ops"} {
		before := tokens(foreign)
		if _, err := c.Exec(ctx, `GRANT `+foreign+` TO adm WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`); err != nil {
			t.Fatalf("%s: %v", foreign, err)
		}
		if after := tokens(foreign); after == before {
			t.Errorf("an ADMIN-only grant of %s to an administrator was left out of the facts:\n%s", foreign, after)
		}
		before = tokens("adm")
		if _, err := c.Exec(ctx, `REVOKE `+foreign+` FROM adm`); err != nil {
			t.Fatal(err)
		}
		if after := tokens("adm"); after == before {
			t.Errorf("the memberof of the administrator did not show the grant of %s", foreign)
		}
	}
}
