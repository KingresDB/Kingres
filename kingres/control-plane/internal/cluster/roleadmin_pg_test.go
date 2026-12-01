// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package cluster

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// adminGrantState says whether kingres_admin is a member of role (the administration grant) and whether role is a direct member of kingres_admin.
func adminGrantState(t *testing.T, c *pgx.Conn, role string) (grant, member bool) {
	t.Helper()
	if err := c.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members am JOIN pg_catalog.pg_roles r ON r.oid = am.roleid
		JOIN pg_catalog.pg_roles m ON m.oid = am.member WHERE r.rolname = $1 AND m.rolname = 'kingres_admin' AND am.admin_option AND NOT am.inherit_option AND NOT am.set_option),
		EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members am JOIN pg_catalog.pg_roles r ON r.oid = am.roleid JOIN pg_catalog.pg_roles m ON m.oid = am.member
		WHERE r.rolname = 'kingres_admin' AND m.rolname = $1)`, role).Scan(&grant, &member); err != nil {
		t.Fatal(err)
	}
	return grant, member
}

func apply(t *testing.T, c *pgx.Conn, spec wire.RoleSpec) error {
	t.Helper()
	ctx := context.Background()
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMemberships(ctx, tx, spec); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

// A second server that holds the administration grant of a role (it made the role while it was leader) receives the memberships of the role with kingres_admin
// in them: the grant is not part of what a sync sends, so it must go before the membership is granted, and a role that is sent without kingres_admin has it again.
func TestApplyMembershipsKeepsTheAdministrationGrantOfTheRole(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	ctx := context.Background()
	for _, s := range []string{
		`CREATE ROLE kingres_admin NOLOGIN`, `CREATE ROLE kingres_ops NOLOGIN`, `CREATE ROLE kingres_readonly NOLOGIN`, `CREATE ROLE kingres_stats NOLOGIN`,
		`CREATE ROLE r1 LOGIN`, `GRANT r1 TO kingres_admin WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`, // as createRole made it on the other server
		`CREATE ROLE grp NOLOGIN`, `GRANT kingres_admin TO grp`, // an administrator group
		`CREATE ROLE r2 LOGIN`, `GRANT r2 TO kingres_admin WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	if g, m := adminGrantState(t, c, "r1"); !g || m {
		t.Fatalf("start: grant %v member %v", g, m)
	}
	// the role becomes an administrator on the leader and is synced here (before the change the sync ended in: role "kingres_admin" is a member of role "r1")
	if err := apply(t, c, wire.RoleSpec{Name: "r1", MemberOf: []wire.Membership{{Role: "kingres_admin", Inherit: true, Set: true}}}); err != nil {
		t.Fatalf("a membership of kingres_admin on a server that holds the administration grant: %v", err)
	}
	if g, m := adminGrantState(t, c, "r1"); g || !m {
		t.Fatalf("an administrator: grant %v, directly in kingres_admin %v", g, m)
	}
	// it applies again unchanged
	if err := apply(t, c, wire.RoleSpec{Name: "r1", MemberOf: []wire.Membership{{Role: "kingres_admin", Inherit: true, Set: true}}}); err != nil {
		t.Fatal(err)
	}
	// and loses it: the grant comes back
	if err := apply(t, c, wire.RoleSpec{Name: "r1", MemberOf: []wire.Membership{}}); err != nil {
		t.Fatal(err)
	}
	if g, m := adminGrantState(t, c, "r1"); !g || m {
		t.Fatalf("after the removal: grant %v member %v", g, m)
	}
	// a role that becomes a member of an administrator group is an administrator through it: the grant would be a cycle there too
	if err := apply(t, c, wire.RoleSpec{Name: "r2", MemberOf: []wire.Membership{{Role: "grp", Inherit: true, Set: true}}}); err != nil {
		t.Fatalf("a membership of a group of administrators: %v", err)
	}
	if g, _ := adminGrantState(t, c, "r2"); g {
		t.Fatal("a role that is an administrator through a group kept the administration grant")
	}
}

// A role that lost kingres_admin under 0.2.0 has no administration grant; the reconcile makes it, once, and leaves the others alone.
func TestReconcileAdminOptionHealsARoleWithoutTheGrant(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	ctx := context.Background()
	for _, s := range []string{
		`CREATE ROLE kingres_admin NOLOGIN`, `CREATE ROLE kingres_ops NOLOGIN`,
		`CREATE ROLE healme LOGIN`,                              // not an administrator, no grant (it lost kingres_admin under 0.2.0)
		`CREATE ROLE boss LOGIN`, `GRANT kingres_admin TO boss`, // an administrator
		`CREATE ROLE su LOGIN SUPERUSER`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	for _, r := range []string{"healme", "boss", "su", "kingres_admin", "kingres_ops", "postgres", "pg_monitor", "absent"} {
		if err := ReconcileAdminOption(ctx, c, r, nil); err != nil {
			t.Fatalf("%s: %v", r, err)
		}
	}
	if g, m := adminGrantState(t, c, "healme"); !g || m {
		t.Fatalf("healme: grant %v member %v", g, m)
	}
	for _, r := range []string{"boss", "su", "kingres_ops"} {
		if g, _ := adminGrantState(t, c, r); g {
			t.Fatalf("%s got the administration grant", r)
		}
	}
	// idempotent
	for i := 0; i < 2; i++ {
		if err := ReconcileAdminOption(ctx, c, "healme", nil); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_auth_members am JOIN pg_catalog.pg_roles r ON r.oid = am.roleid WHERE r.rolname = 'healme'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("grants of healme: %d (%v)", n, err)
	}
}
