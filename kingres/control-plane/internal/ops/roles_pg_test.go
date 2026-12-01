// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// roleActor opens the connection of a signed-in role: the service connection, then SET ROLE to the actor, so that PostgreSQL's own checks apply to it.
type roleActor struct{ in *pgtest.Instance }

func (a roleActor) Connect(ctx context.Context, db, role string) (*pgx.Conn, error) {
	c, err := pgx.Connect(ctx, a.in.DSN(db))
	if err != nil {
		return nil, err
	}
	if _, err := c.Exec(ctx, "SET ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		_ = c.Close(ctx)
		return nil, err
	}
	return c, nil
}

func (roleActor) Revoke(context.Context, string) {}

// clusterRoleState reads, for a role, which cluster roles it is a member of, whether kingres_admin is a member of it (the ADMIN OPTION grant that createRole
// makes) and whether it has CREATEROLE.
func clusterRoleState(t *testing.T, c *pgx.Conn, role string) (member []string, adminOverIt, createRole bool) {
	t.Helper()
	ctx := context.Background()
	rows, err := c.Query(ctx, `SELECT g.rolname FROM pg_catalog.pg_auth_members am JOIN pg_catalog.pg_roles g ON g.oid = am.roleid
		JOIN pg_catalog.pg_roles m ON m.oid = am.member WHERE m.rolname = $1 AND g.rolname LIKE 'kingres\_%' ORDER BY 1`, role)
	if err != nil {
		t.Fatal(err)
	}
	if member, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members am JOIN pg_catalog.pg_roles g ON g.oid = am.roleid
		JOIN pg_catalog.pg_roles m ON m.oid = am.member WHERE g.rolname = $1 AND m.rolname = 'kingres_admin' AND am.admin_option)`, role).Scan(&adminOverIt); err != nil {
		t.Fatal(err)
	}
	if err := c.QueryRow(ctx, `SELECT rolcreaterole FROM pg_catalog.pg_roles WHERE rolname = $1`, role).Scan(&createRole); err != nil {
		t.Fatal(err)
	}
	return member, adminOverIt, createRole
}

// A role made without cluster roles can be given kingres_admin afterwards (the ADMIN OPTION grant that createRole made to kingres_admin is a membership
// cycle with the new membership and has to go first), and can lose it again (the grant comes back); the same for the other cluster roles, in both directions.
func TestIntegrationSetClusterRolesOfRoleMadeWithoutThem(t *testing.T) {
	o, in := pgOps(t)
	o.Roles = roleActor{in: in}
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	for _, s := range []string{
		`CREATE ROLE kingres_admin NOLOGIN`, `CREATE ROLE kingres_ops NOLOGIN`, `CREATE ROLE kingres_readonly NOLOGIN`, `CREATE ROLE kingres_stats NOLOGIN`,
		// the signed-in administrator, and a second one so that the last administrator is never the one that is changed
		`CREATE ROLE adm LOGIN CREATEROLE CREATEDB`, `GRANT kingres_admin TO adm`,
		`CREATE ROLE adm2 LOGIN CREATEROLE CREATEDB`, `GRANT kingres_admin TO adm2`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	set := func(role string, want ...string) {
		t.Helper()
		if err := o.SetClusterRoles(ctx, "adm", role, want); err != nil {
			t.Fatalf("setClusterRoles %s %v: %v", role, want, err)
		}
	}
	state := func(role string, member string, admin, createRole bool) {
		t.Helper()
		got, adm, cr := clusterRoleState(t, c, role)
		if strings.Join(got, ",") != member || adm != admin || cr != createRole {
			t.Fatalf("%s: member of [%s], kingres_admin administers it %v, createrole %v; want [%s] %v %v", role, strings.Join(got, ","), adm, cr, member, admin, createRole)
		}
	}

	// made without cluster roles: kingres_admin administers the role
	if err := o.CreateRole(ctx, "adm", api.RoleCreateRequest{Name: "plain"}); err != nil {
		t.Fatal(err)
	}
	state("plain", "", true, false)

	set("plain", "kingres_admin") // the reported failure: role "kingres_admin" is a member of role "plain"
	state("plain", "kingres_admin", false, true)
	marker := func(role string, on bool) {
		t.Helper()
		var got bool
		if err := c.QueryRow(ctx, `SELECT coalesce(shobj_description(oid, 'pg_authid'), '') LIKE '%kingres:admin-grant-suspended%' FROM pg_roles WHERE rolname = $1`, role).Scan(&got); err != nil || got != on {
			t.Fatalf("%s: marker of a suspended grant %v (%v), want %v", role, got, err, on)
		}
	}
	marker("plain", true)         // kingresd took the grant away and says so
	set("plain", "kingres_admin") // the same again changes nothing
	state("plain", "kingres_admin", false, true)

	set("plain", "kingres_ops", "kingres_readonly") // the removal of kingres_admin: the administration grant is back
	state("plain", "kingres_ops,kingres_readonly", true, true)
	marker("plain", false)
	set("plain", "kingres_admin", "kingres_stats") // and the reverse, together with another cluster role
	state("plain", "kingres_admin,kingres_stats", false, true)

	set("plain") // no cluster role at all
	state("plain", "", true, true)
	set("plain", "kingres_ops") // an ordinary cluster role on a role that kingres_admin administers
	state("plain", "kingres_ops", true, true)
	set("plain")
	state("plain", "", true, true)

	// made with kingres_admin: it loses it and gains it again
	adminFlag := []string{"kingres_admin"}
	if err := o.CreateRole(ctx, "adm", api.RoleCreateRequest{Name: "boss", ClusterRoles: adminFlag}); err != nil {
		t.Fatal(err)
	}
	state("boss", "kingres_admin", false, true)
	set("boss", "kingres_readonly")
	state("boss", "kingres_readonly", true, true)
	set("boss", "kingres_admin", "kingres_readonly")
	state("boss", "kingres_admin,kingres_readonly", false, true)

	// a role that kingresd never took the grant from does not get it: one that a superuser made, or one that lost kingres_admin under 0.2.0
	if _, err := c.Exec(ctx, `CREATE ROLE by_hand LOGIN`); err != nil {
		t.Fatal(err)
	}
	set("by_hand")
	state("by_hand", "", false, false)
	set("by_hand", "kingres_admin")
	state("by_hand", "kingres_admin", false, true)
	set("by_hand")
	state("by_hand", "", false, true)
	marker("by_hand", false)

	// the last administrator that can sign in is still protected
	set("adm2")
	set("boss")
	// adm is the only administrator that can sign in now (boss and adm2 gave theirs up): taking it away is refused
	if err := o.SetClusterRoles(ctx, "adm", "adm", nil); err == nil {
		t.Fatal("the last administrator lost kingres_admin")
	}
	state("adm", "kingres_admin", false, true)
}

// The membership a role is refused for (CP-05) is followed up through any number of roles to a superuser, REPLICATION or BYPASSRLS role, not only to a predefined role.
func TestIntegrationRefuseDangerousTargetFollowsTheChain(t *testing.T) {
	_, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	for _, s := range []string{
		`CREATE ROLE su_parent NOLOGIN SUPERUSER`, `CREATE ROLE repl_parent NOLOGIN REPLICATION`, `CREATE ROLE rls_parent NOLOGIN BYPASSRLS`,
		`CREATE ROLE mid NOLOGIN`, `GRANT su_parent TO mid`, `CREATE ROLE two_levels NOLOGIN`, `GRANT mid TO two_levels`,
		`CREATE ROLE via_su LOGIN`, `GRANT su_parent TO via_su WITH SET TRUE`, `CREATE ROLE via_repl LOGIN`, `GRANT repl_parent TO via_repl`,
		`CREATE ROLE via_rls LOGIN`, `GRANT rls_parent TO via_rls`, `CREATE ROLE harmless LOGIN`, `CREATE ROLE grp NOLOGIN`, `GRANT grp TO harmless`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	for _, r := range []string{"via_su", "two_levels", "via_repl", "via_rls", "su_parent"} {
		if err := refuseDangerousTarget(ctx, c, r); err == nil {
			t.Errorf("%s is not refused", r)
		}
	}
	for _, r := range []string{"harmless", "grp"} {
		if err := refuseDangerousTarget(ctx, c, r); err != nil {
			t.Errorf("%s is refused: %v", r, err)
		}
	}
}

// An administrator is not made dangerous by the roles below it: kingres_admin is a member of every role the API made (ADMIN, no INHERIT, no SET), and the creator of a
// role is a member of it with the bare ADMIN option. A superuser who makes one of those roles REPLICATION or BYPASSRLS must not lock the administrators out of the
// workbench and the imports (the check of a session follows INHERIT and SET only), while the same role is still refused as a target of a membership.
func TestIntegrationAnAdministratorIsNotDangerousBecauseOfTheRolesBelow(t *testing.T) {
	_, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	for _, s := range []string{
		`CREATE ROLE kingres_admin NOLOGIN`, `CREATE ROLE boss LOGIN CREATEROLE`, `GRANT kingres_admin TO boss`,
		`CREATE ROLE api1 LOGIN`, `GRANT api1 TO kingres_admin WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`, // what createRole makes
		`SET ROLE boss`, `CREATE ROLE bc LOGIN`, `RESET ROLE`, // boss has the bare ADMIN option on bc
		`ALTER ROLE api1 REPLICATION`, `ALTER ROLE bc BYPASSRLS`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	for _, who := range []string{"boss", "kingres_admin"} {
		var bad bool
		if err := c.QueryRow(ctx, dangerousActorSQL, DangerousPredefinedRoles, who).Scan(&bad); err != nil || bad {
			t.Errorf("%s is dangerous as a session (%v, %v)", who, bad, err)
		}
	}
	// the session itself: boss signed in, the check of the workbench and of the imports
	bc, err := pgx.Connect(ctx, in.DSN("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bc.Close(ctx) }()
	if _, err := bc.Exec(ctx, `SET ROLE boss`); err != nil {
		t.Fatal(err)
	}
	if bad, err := dangerousRole(ctx, bc); err != nil || bad {
		t.Errorf("the workbench refuses the administrator: %v %v", bad, err)
	}
	// as a target the two roles are refused
	for _, r := range []string{"api1", "bc"} {
		if err := refuseDangerousTarget(ctx, c, r); err == nil {
			t.Errorf("%s is not refused as a target", r)
		}
	}
	// (the administrator is refused as a target as well, by design: the members of a role inherit its ADMIN option on bc, so one of them could grant bc to himself)
	// and a role that can really become a REPLICATION role is dangerous as a session
	if _, err := c.Exec(ctx, `CREATE ROLE can_become LOGIN`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `GRANT api1 TO can_become WITH SET TRUE`); err != nil {
		t.Fatal(err)
	}
	var bad bool
	if err := c.QueryRow(ctx, dangerousActorSQL, DangerousPredefinedRoles, "can_become").Scan(&bad); err != nil || !bad {
		t.Errorf("a role that can SET ROLE to a REPLICATION role is not dangerous (%v, %v)", bad, err)
	}
}
