// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package cluster

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// roleAdminState says whether kingres_admin holds the administration grant of role (a grant with ADMIN OPTION and neither INHERIT nor SET), whether role is a direct
// member of kingres_admin, and whether role carries the marker of a suspended grant.
func roleAdminState(t *testing.T, c *pgx.Conn, role string) (grant, member, marked bool) {
	t.Helper()
	if err := c.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members am JOIN pg_catalog.pg_roles r ON r.oid = am.roleid
		JOIN pg_catalog.pg_roles m ON m.oid = am.member WHERE r.rolname = $1 AND m.rolname = 'kingres_admin' AND am.admin_option AND NOT am.inherit_option AND NOT am.set_option),
		EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members am JOIN pg_catalog.pg_roles r ON r.oid = am.roleid JOIN pg_catalog.pg_roles m ON m.oid = am.member
		WHERE r.rolname = 'kingres_admin' AND m.rolname = $1),
		position(E'\nkingres:admin-grant-suspended\n' in E'\n' || coalesce(pg_catalog.shobj_description((SELECT oid FROM pg_catalog.pg_roles WHERE rolname = $1), 'pg_authid'), '') || E'\n') > 0`, role).
		Scan(&grant, &member, &marked); err != nil {
		t.Fatal(err)
	}
	return grant, member, marked
}

func raWant(t *testing.T, c *pgx.Conn, role string, grant, member, marked bool) {
	t.Helper()
	g, m, k := roleAdminState(t, c, role)
	if g != grant || m != member || k != marked {
		t.Fatalf("%s: grant %v, administrator %v, marker %v; want %v %v %v", role, g, m, k, grant, member, marked)
	}
}

func raApply(t *testing.T, c *pgx.Conn, spec wire.RoleSpec) ([]AdminGrantNote, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := applyMemberships(ctx, tx, spec)
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return notes, tx.Commit(ctx)
}

func raExec(t *testing.T, c *pgx.Conn, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := c.Exec(context.Background(), s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func startRoles(t *testing.T) *pgx.Conn {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	c := pgtest.Start(t, nil).Connect(t, "postgres")
	raExec(t, c, `CREATE ROLE kingres_admin NOLOGIN`, `CREATE ROLE kingres_ops NOLOGIN`, `CREATE ROLE kingres_readonly NOLOGIN`, `CREATE ROLE kingres_stats NOLOGIN`)
	return c
}

const grantSQL = ` TO kingres_admin WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`

var adminSpec = []wire.Membership{{Role: "kingres_admin", Inherit: true, Set: true}}

// Round trip on a server that holds the grant (it made the role while it was leader, or it is the leader): the role becomes an administrator (the grant goes and
// kingresd records it), the sync is applied again (nothing changes), the role stops being one (the grant is back and the record is cleared).
func TestAdministrationGrantRoundTrip(t *testing.T) {
	c := startRoles(t)
	raExec(t, c, `CREATE ROLE r1 LOGIN`, `GRANT r1`+grantSQL)
	raWant(t, c, "r1", true, false, false)
	for i := 0; i < 2; i++ {
		if _, err := raApply(t, c, wire.RoleSpec{Name: "r1", MemberOf: adminSpec}); err != nil {
			t.Fatalf("a membership of kingres_admin on a server that holds the administration grant: %v", err)
		}
		raWant(t, c, "r1", false, true, true)
	}
	for i := 0; i < 2; i++ { // and a repeated sync adds nothing twice
		if _, err := raApply(t, c, wire.RoleSpec{Name: "r1", MemberOf: []wire.Membership{}}); err != nil {
			t.Fatal(err)
		}
		raWant(t, c, "r1", true, false, false)
	}
	var n int
	if err := c.QueryRow(context.Background(), `SELECT count(*) FROM pg_catalog.pg_auth_members am JOIN pg_catalog.pg_roles r ON r.oid = am.roleid WHERE r.rolname = 'r1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("grants of r1: %d (%v)", n, err)
	}
	// a follower that never had the grant records nothing and never makes one
	raExec(t, c, `CREATE ROLE r2 LOGIN`)
	for _, spec := range []wire.RoleSpec{{Name: "r2", MemberOf: adminSpec}, {Name: "r2", MemberOf: []wire.Membership{}}} {
		if _, err := raApply(t, c, spec); err != nil {
			t.Fatal(err)
		}
		raWant(t, c, "r2", false, len(spec.MemberOf) > 0, false)
	}
}

// The roles below a role that becomes an administrator (a member, two levels down, and the sorted case: a member that sorts before its group is synced first)
// lose the grant too, in the same step, and get it back together when the path to kingres_admin is gone.
func TestAdministrationGrantOfTheRolesBelow(t *testing.T) {
	c := startRoles(t)
	raExec(t, c, `CREATE ROLE z_group NOLOGIN`, `CREATE ROLE m_mid NOLOGIN`, `CREATE ROLE a_leaf LOGIN`, `CREATE ROLE b_other LOGIN`,
		`GRANT z_group TO m_mid`, `GRANT m_mid TO a_leaf`, `GRANT z_group TO b_other`)
	for _, r := range []string{"z_group", "m_mid", "a_leaf", "b_other"} {
		raExec(t, c, `GRANT `+r+grantSQL)
	}
	// the sync of a follower, sorted by name: the leaf first (it is a member of the group, which is not an administrator yet)
	for _, spec := range []wire.RoleSpec{
		{Name: "a_leaf", MemberOf: []wire.Membership{{Role: "m_mid", Inherit: true, Set: true}}},
		{Name: "b_other", MemberOf: []wire.Membership{{Role: "z_group", Inherit: true, Set: true}}},
		{Name: "m_mid", MemberOf: []wire.Membership{{Role: "z_group", Inherit: true, Set: true}}},
		{Name: "z_group", MemberOf: adminSpec},
	} {
		if _, err := raApply(t, c, spec); err != nil {
			t.Fatalf("%s: %v", spec.Name, err)
		}
	}
	for _, r := range []string{"z_group", "m_mid", "a_leaf", "b_other"} {
		g, _, k := roleAdminState(t, c, r)
		if g || !k {
			t.Fatalf("%s: grant %v marker %v after its group became an administrator", r, g, k)
		}
	}
	// the group stops being an administrator: all four come back
	if _, err := raApply(t, c, wire.RoleSpec{Name: "z_group", MemberOf: []wire.Membership{}}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{"z_group", "m_mid", "a_leaf", "b_other"} {
		raWant(t, c, r, true, false, false)
	}
	// a role that joins a group that is an administrator already loses it too
	raExec(t, c, `CREATE ROLE late LOGIN`, `GRANT late`+grantSQL)
	if _, err := raApply(t, c, wire.RoleSpec{Name: "z_group", MemberOf: adminSpec}); err != nil {
		t.Fatal(err)
	}
	if _, err := raApply(t, c, wire.RoleSpec{Name: "late", MemberOf: []wire.Membership{{Role: "m_mid", Inherit: true, Set: true}}}); err != nil {
		t.Fatalf("a role that joins a group of administrators: %v", err)
	}
	raWant(t, c, "late", false, false, true)
}

// kingresd never makes the grant for a role it did not take it from: a role that a superuser made, a role that lost kingres_admin under 0.2.0, dangerous roles,
// whatever else is synced or reconciled around them.
func TestAdministrationGrantIsNeverMadeForOtherRoles(t *testing.T) {
	c := startRoles(t)
	ctx := context.Background()
	raExec(t, c, `CREATE ROLE app_owner NOLOGIN`, `GRANT pg_read_all_data TO app_owner`, `CREATE ROLE replicator LOGIN REPLICATION`,
		`CREATE ROLE cron_job_role LOGIN`, `CREATE ROLE progrole NOLOGIN`, `GRANT pg_execute_server_program TO progrole`,
		`CREATE ROLE old020 LOGIN`, // lost kingres_admin under 0.2.0: no grant, no marker
		`CREATE ROLE su LOGIN SUPERUSER`, `CREATE ROLE other LOGIN`, `GRANT other`+grantSQL)
	for _, r := range []string{"app_owner", "replicator", "cron_job_role", "progrole", "old020", "su", "kingres_ops", "postgres", "pg_monitor", "absent"} {
		for _, parents := range [][]string{nil, {"kingres_admin"}, {"other"}} {
			if notes, err := ReconcileAdminOption(ctx, c, r, parents); err != nil || len(notes) != 0 {
				t.Fatalf("%s %v: %v %v", r, parents, notes, err)
			}
		}
	}
	// a membership that is added and removed again, and the sync of other roles, change nothing for them
	for _, spec := range []wire.RoleSpec{
		{Name: "old020", MemberOf: adminSpec}, {Name: "old020", MemberOf: []wire.Membership{}}, {Name: "other", MemberOf: adminSpec}, {Name: "other", MemberOf: []wire.Membership{}},
		{Name: "app_owner", MemberOf: []wire.Membership{{Role: "pg_read_all_data", Inherit: true, Set: true}}}, {Name: "replicator", MemberOf: []wire.Membership{}},
	} {
		if _, err := raApply(t, c, spec); err != nil {
			t.Fatalf("%v: %v", spec, err)
		}
	}
	for _, r := range []string{"app_owner", "replicator", "cron_job_role", "progrole", "old020", "su", "kingres_ops"} {
		if g, _, k := roleAdminState(t, c, r); g || k {
			t.Fatalf("%s got the grant (%v) or the marker (%v)", r, g, k)
		}
	}
	raWant(t, c, "other", true, false, false) // its own grant was suspended and came back
}

// A role whose grant kingresd suspended does not get it back while it is dangerous (REPLICATION, BYPASSRLS, a predefined role that reaches files or programs):
// that is reported and the marker stays; when the danger is gone the grant comes back.
func TestAdministrationGrantIsNotGivenBackToADangerousRole(t *testing.T) {
	c := startRoles(t)
	ctx := context.Background()
	cases := map[string]struct{ sql, member string }{
		"viaprogram": {`GRANT pg_execute_server_program TO viaprogram`, "pg_execute_server_program"},
		"viafiles":   {`GRANT pg_read_server_files TO viafiles`, "pg_read_server_files"},
		"repl":       {`ALTER ROLE repl REPLICATION`, ""},
		"bypass":     {`ALTER ROLE bypass BYPASSRLS`, ""},
	}
	for r, danger := range cases {
		raExec(t, c, `CREATE ROLE `+r+` LOGIN`, `GRANT `+r+grantSQL)
		if _, err := raApply(t, c, wire.RoleSpec{Name: r, MemberOf: adminSpec}); err != nil { // suspended and recorded
			t.Fatalf("%s: %v", r, err)
		}
		raWant(t, c, r, false, true, true)
		raExec(t, c, danger.sql) // it became dangerous (by what an operator did in SQL) while it was an administrator
		keep := []wire.Membership{}
		if danger.member != "" {
			keep = append(keep, wire.Membership{Role: danger.member, Inherit: true, Set: true})
		}
		notes, err := raApply(t, c, wire.RoleSpec{Name: r, MemberOf: keep})
		if err != nil {
			t.Fatalf("%s: %v", r, err)
		}
		if len(notes) != 1 || notes[0].Role != r || !strings.Contains(notes[0].String(), "was not given back") {
			t.Fatalf("%s: notes %v", r, notes)
		}
		raWant(t, c, r, false, false, true)
	}
	// the danger is gone: the grant comes back
	raExec(t, c, `REVOKE pg_execute_server_program FROM viaprogram`)
	if notes, err := ReconcileAdminOption(ctx, c, "viaprogram", nil); err != nil || len(notes) != 0 {
		t.Fatalf("%v %v", notes, err)
	}
	raWant(t, c, "viaprogram", true, false, false)
}

// A grantor with a name that sqlx refuses (a quote, a line break) must not stop the sync: the grant is removed whoever made it.
func TestAdministrationGrantWithAnUnusualGrantor(t *testing.T) {
	c := startRoles(t)
	// a line break in the name where the server allows it (PostgreSQL 19 refuses it), a quote and a space everywhere
	name := "od\"d\nname"
	if _, err := c.Exec(context.Background(), `CREATE ROLE `+pgx.Identifier{name}.Sanitize()+` LOGIN CREATEROLE`); err != nil {
		name = "od\"d name"
		raExec(t, c, `CREATE ROLE `+pgx.Identifier{name}.Sanitize()+` LOGIN CREATEROLE`)
	}
	raExec(t, c, `SET ROLE `+pgx.Identifier{name}.Sanitize(), `CREATE ROLE made_by_odd LOGIN`, `GRANT made_by_odd`+grantSQL, `RESET ROLE`)
	var grantor string
	if err := c.QueryRow(context.Background(), `SELECT g.rolname FROM pg_catalog.pg_auth_members am JOIN pg_catalog.pg_roles r ON r.oid = am.roleid
		JOIN pg_catalog.pg_roles g ON g.oid = am.grantor WHERE r.rolname = 'made_by_odd' AND am.member = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = 'kingres_admin')`).Scan(&grantor); err != nil || grantor != name {
		t.Fatalf("the grantor is %q (%v)", grantor, err)
	}
	if _, err := raApply(t, c, wire.RoleSpec{Name: "made_by_odd", MemberOf: adminSpec}); err != nil {
		t.Fatalf("a grant made by a role with an unusual name: %v", err)
	}
	raWant(t, c, "made_by_odd", false, true, true)
	if _, err := raApply(t, c, wire.RoleSpec{Name: "made_by_odd", MemberOf: []wire.Membership{}}); err != nil {
		t.Fatal(err)
	}
	raWant(t, c, "made_by_odd", true, false, false)
}

// A marked role that is a member of a superuser, REPLICATION or BYPASSRLS role, directly or through other roles, does not get the grant back (the holder of the
// grant could use it to reach the role: ADMIN OPTION lets him grant the role to himself); the chain is followed by any membership.
func TestAdministrationGrantIsNotGivenBackToARoleInADangerousChain(t *testing.T) {
	c := startRoles(t)
	ctx := context.Background()
	raExec(t, c, `CREATE ROLE su_parent NOLOGIN SUPERUSER`, `CREATE ROLE repl_parent NOLOGIN REPLICATION`, `CREATE ROLE rls_parent NOLOGIN BYPASSRLS`,
		`CREATE ROLE mid_su NOLOGIN`, `GRANT su_parent TO mid_su`, `CREATE ROLE mid_mid NOLOGIN`, `GRANT mid_su TO mid_mid`)
	chains := []struct {
		role, parent string
		bare         bool
	}{
		{"c_super", "su_parent", false}, {"c_super2", "mid_su", false}, {"c_super3", "mid_mid", false}, {"c_repl", "repl_parent", false}, {"c_rls", "rls_parent", false},
		{"c_bareadm", "su_parent", true}, // a bare ADMIN option on the membership: its holder can grant himself the role
	}
	for _, ch := range chains {
		raExec(t, c, `CREATE ROLE `+ch.role+` LOGIN`, `GRANT `+ch.role+grantSQL)
		if _, err := raApply(t, c, wire.RoleSpec{Name: ch.role, MemberOf: adminSpec}); err != nil {
			t.Fatalf("%s: %v", ch.role, err)
		}
		m := wire.Membership{Role: ch.parent, Inherit: !ch.bare, Set: !ch.bare, Admin: ch.bare}
		notes, err := raApply(t, c, wire.RoleSpec{Name: ch.role, MemberOf: []wire.Membership{m}})
		if err != nil {
			t.Fatalf("%s: %v", ch.role, err)
		}
		if len(notes) != 1 || notes[0].Role != ch.role {
			t.Fatalf("%s: notes %v", ch.role, notes)
		}
		raWant(t, c, ch.role, false, false, true)
	}
	// the chain is gone: the grant comes back
	raExec(t, c, `REVOKE su_parent FROM c_super`)
	if notes, err := ReconcileAdminOption(ctx, c, "c_super", nil); err != nil || len(notes) != 0 {
		t.Fatalf("%v %v", notes, err)
	}
	raWant(t, c, "c_super", true, false, false)
}

// The give-back is judged after the memberships of the same change are granted, and a role that holds the grant and is dangerous after the change loses it
// (recorded, so that it comes back when the danger is gone).
func TestAdministrationGrantIsJudgedAfterTheMembershipsOfTheChange(t *testing.T) {
	c := startRoles(t)
	raExec(t, c, `CREATE ROLE su_parent NOLOGIN SUPERUSER`, `CREATE ROLE gets_danger LOGIN`, `GRANT gets_danger`+grantSQL)
	if _, err := raApply(t, c, wire.RoleSpec{Name: "gets_danger", MemberOf: adminSpec}); err != nil {
		t.Fatal(err)
	}
	// one change: it stops being an administrator and becomes a member of a superuser role
	notes, err := raApply(t, c, wire.RoleSpec{Name: "gets_danger", MemberOf: []wire.Membership{{Role: "su_parent", Inherit: true, Set: true}}})
	if err != nil || len(notes) != 1 {
		t.Fatalf("%v %v", notes, err)
	}
	raWant(t, c, "gets_danger", false, false, true)
	// a role that holds the grant and is dangerous after the change loses it, with a note
	raExec(t, c, `CREATE ROLE holder LOGIN`, `GRANT holder`+grantSQL)
	notes, err = raApply(t, c, wire.RoleSpec{Name: "holder", MemberOf: []wire.Membership{{Role: "su_parent", Inherit: true, Set: true}}})
	if err != nil || len(notes) != 1 || !strings.Contains(notes[0].String(), "was removed") {
		t.Fatalf("%v %v", notes, err)
	}
	raWant(t, c, "holder", false, false, true)
	// the danger is gone: it comes back at the next change of the role
	if _, err := raApply(t, c, wire.RoleSpec{Name: "holder", MemberOf: []wire.Membership{}}); err != nil {
		t.Fatal(err)
	}
	raWant(t, c, "holder", true, false, false)
}

func commentOf(t *testing.T, c *pgx.Conn, role string) (string, bool) {
	t.Helper()
	var s *string
	if err := c.QueryRow(context.Background(), `SELECT pg_catalog.shobj_description(oid, 'pg_authid') FROM pg_catalog.pg_roles WHERE rolname = $1`, role).Scan(&s); err != nil {
		t.Fatal(err)
	}
	if s == nil {
		return "", false
	}
	return *s, true
}

// The marker is one line of the comment; the text of the operator is kept byte for byte through the round trip, and a comment that only mentions the marker in a
// sentence has none.
func TestAdministrationGrantMarkerIsALineOfTheComment(t *testing.T) {
	c := startRoles(t)
	for name, comment := range map[string]string{
		"c_before": "ops note\nkingres:admin-grant-suspended", "c_after": "kingres:admin-grant-suspended\nops note", "c_plain": "  an  operator note \n", "c_none": "",
		"c_sentence": "note kingres:admin-grant-suspended note",
	} {
		raExec(t, c, `CREATE ROLE `+name+` LOGIN`, `GRANT `+name+grantSQL)
		if comment != "" {
			raExec(t, c, `COMMENT ON ROLE `+name+` IS '`+comment+`'`)
		}
		before, _ := commentOf(t, c, name)
		if _, err := raApply(t, c, wire.RoleSpec{Name: name, MemberOf: adminSpec}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		during, _ := commentOf(t, c, name)
		if !hasMarkerLine(during) || (comment != "" && !strings.Contains(during, strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(comment, "kingres:admin-grant-suspended\n", ""), "\nkingres:admin-grant-suspended", "")))) {
			t.Fatalf("%s: comment %q while suspended", name, during)
		}
		if _, err := raApply(t, c, wire.RoleSpec{Name: name, MemberOf: []wire.Membership{}}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		after, has := commentOf(t, c, name)
		if name == "c_none" {
			if has {
				t.Fatalf("%s: the comment is left as %q", name, after)
			}
		} else if hasMarkerLine(before) {
			// a marker the operator wrote is cleared with the grant given back; the rest of the text is theirs, byte for byte
			if hasMarkerLine(after) || strings.TrimSpace(after) != "ops note" {
				t.Fatalf("%s: comment %q", name, after)
			}
		} else if after != before {
			t.Fatalf("%s: comment %q after the round trip, was %q", name, after, before)
		}
		raWant(t, c, name, true, false, false)
	}
	if hasMarkerLine("note kingres:admin-grant-suspended note") || !hasMarkerLine("a\nkingres:admin-grant-suspended\nb") {
		t.Fatal("hasMarkerLine")
	}
}

// A marker that someone wrote by hand is honoured (the design: the record is in the comment); a failing write changes nothing; MarkAdminGrantSuspended records
// next to the text of the operator.
func TestAdministrationGrantMarkerWrittenByHandAndFailingWrites(t *testing.T) {
	c := startRoles(t)
	ctx := context.Background()
	raExec(t, c, `CREATE ROLE handmade LOGIN`, `COMMENT ON ROLE handmade IS 'kingres:admin-grant-suspended'`)
	if notes, err := ReconcileAdminOption(ctx, c, "handmade", nil); err != nil || len(notes) != 0 {
		t.Fatalf("%v %v", notes, err)
	}
	raWant(t, c, "handmade", true, false, false)
	// the record of createRole
	raExec(t, c, `CREATE ROLE api_admin LOGIN`, `COMMENT ON ROLE api_admin IS 'team x'`)
	for i := 0; i < 2; i++ {
		if err := MarkAdminGrantSuspended(ctx, c, "api_admin"); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := commentOf(t, c, "api_admin"); got != "team x\nkingres:admin-grant-suspended" {
		t.Fatalf("comment %q", got)
	}
	if notes, err := ReconcileAdminOption(ctx, c, "api_admin", nil); err != nil || len(notes) != 0 {
		t.Fatalf("%v %v", notes, err)
	}
	raWant(t, c, "api_admin", true, false, false)
	if got, _ := commentOf(t, c, "api_admin"); got != "team x" {
		t.Fatalf("comment %q", got)
	}
	// a write that fails (a read-only transaction): an error, and nothing changed
	raExec(t, c, `CREATE ROLE ro_case LOGIN`, `GRANT ro_case`+grantSQL)
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SET TRANSACTION READ ONLY`); err != nil {
		t.Fatal(err)
	}
	if err := RevokeAdminOption(ctx, tx, "ro_case", []string{"kingres_admin"}); err == nil {
		t.Fatal("a write in a read-only transaction succeeded")
	}
	_ = tx.Rollback(ctx)
	raWant(t, c, "ro_case", true, false, false)
}
