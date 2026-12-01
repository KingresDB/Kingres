// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The administration grant. createRole lets every kingres_admin manage a role it makes by making kingres_admin a MEMBER of the new role, with ADMIN OPTION and
// without INHERIT or SET (PostgreSQL has no other way to give an administrator the right to manage a role). That grant is a membership cycle with a membership of
// the role in kingres_admin, so a role that is an administrator, or a member of one, cannot carry it and is managed by the service role.
//
// ReconcileAdminOption keeps that rule on every server, wherever memberships are applied (the cluster-role change, a role sync, the full sync of a new server):
//
//   - The revoking direction is unconditional: a role that is, or is about to become, kingres_admin or a member of it loses the grant, and so does every role
//     below it (its members, directly or through other roles), because the cycle would be made by any of them. A grant is only ever removed, which narrows power.
//   - The granting direction is only for what kingresd took away itself. When it revokes a grant it records that, in the role on the instance it revoked it on (a
//     marker in the comment of the role, a shared object that is dropped with the role and travels with the instance to its standbys); when the role is no longer an
//     administrator, kingresd gives the grant back to a role that has the marker, clears the marker, and never to a role that has none: a role that a superuser made,
//     a role made by 0.2.0 that lost kingres_admin, a role whose grant an operator removed on purpose all stay as they are. The record is kept per server because
//     the grant itself is not replicated: a server that never had the grant records nothing and so never makes one. A role that is a superuser, has REPLICATION or
//     BYPASSRLS, or leads to a predefined role that reaches the server's files or programs (DangerousTargetSQL) does not get the grant back; that is reported, and the
//     marker stays.

// adminGrantMarker is the text kingresd adds to the comment of a role whose administration grant it suspended.
const adminGrantMarker = "kingres:admin-grant-suspended"

// roleQuerier is what the reconcile needs of a connection or a transaction.
type roleQuerier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func execQ(ctx context.Context, q roleQuerier, b *sqlx.Builder) error {
	st, err := b.Build()
	if err != nil {
		return errNotQuoted
	}
	_, err = q.Exec(ctx, st.SQL, st.Args...)
	return err
}

// adminReachableSQL says whether a role is kingres_admin or a member of it, directly or through other roles (any membership edge: PostgreSQL refuses a cycle
// whatever the options).
const adminReachableSQL = `WITH RECURSIVE g(member) AS (
    SELECT a.member FROM pg_catalog.pg_auth_members a WHERE a.roleid = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = 'kingres_admin')
  UNION
    SELECT a.member FROM pg_catalog.pg_auth_members a JOIN g ON a.roleid = g.member)
SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname = $1 AND (r.rolname = 'kingres_admin' OR r.oid IN (SELECT member FROM g)))`

// rolesBelowSQL lists the roles below a role: its members, directly or through other roles. The administration grant itself (kingres_admin as a member of the role)
// is not an edge of the walk.
const rolesBelowSQL = `WITH RECURSIVE d(member) AS (
    SELECT a.member FROM pg_catalog.pg_auth_members a WHERE a.roleid = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = $1)
      AND a.member <> (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = 'kingres_admin')
  UNION
    SELECT a.member FROM pg_catalog.pg_auth_members a JOIN d ON a.roleid = d.member
      WHERE a.member <> (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = 'kingres_admin'))
SELECT r.rolname FROM pg_catalog.pg_roles r WHERE r.oid IN (SELECT member FROM d) ORDER BY 1`

// AdminGrantNote says that the administration grant of a role was not given back, and why.
type AdminGrantNote struct{ Role, Reason string }

func (n AdminGrantNote) String() string {
	return "the administration grant of the role " + truncName(n.Role) + " was not given back: " + n.Reason
}

// ReconcileAdminOption applies the rule above to role and to every role below it. parents are the roles that role is about to become a member of (what a membership
// change is going to grant, so that the grant that would make a cycle goes first); nil for a role that is not changing. Idempotent. It never touches kingres_admin,
// the other cluster roles, the service role, a superuser or a role of PostgreSQL, and nothing for a role that does not exist or an instance without kingres_admin.
// The notes list the roles whose grant was kept back (to be logged by the caller; they are not errors).
func ReconcileAdminOption(ctx context.Context, q roleQuerier, role string, parents []string) ([]AdminGrantNote, error) {
	return reconcileAdminOption(ctx, q, role, parents, true)
}

// RevokeAdminOption is the revoking half of ReconcileAdminOption only, for the moment before the memberships of a change are granted: nothing is made, a grant that
// would be a cycle with them is removed (and recorded).
func RevokeAdminOption(ctx context.Context, q roleQuerier, role string, parents []string) error {
	_, err := reconcileAdminOption(ctx, q, role, parents, false)
	return err
}

func reconcileAdminOption(ctx context.Context, q roleQuerier, role string, parents []string, giveBack bool) ([]AdminGrantNote, error) {
	if skipAdminGrant(role) {
		return nil, nil
	}
	var exists, adminExists bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = $1), EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'kingres_admin')`, role).
		Scan(&exists, &adminExists); err != nil {
		return nil, err
	}
	if !exists || !adminExists {
		return nil, nil
	}
	becoming := false
	for _, p := range parents {
		if err := q.QueryRow(ctx, adminReachableSQL, p).Scan(&becoming); err != nil {
			return nil, err
		}
		if becoming {
			break
		}
	}
	rows, err := q.Query(ctx, rolesBelowSQL, role)
	if err != nil {
		return nil, err
	}
	below, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var notes []AdminGrantNote
	for _, r := range append([]string{role}, below...) {
		if skipAdminGrant(r) {
			continue
		}
		admin := becoming
		if !admin {
			if err := q.QueryRow(ctx, adminReachableSQL, r).Scan(&admin); err != nil {
				return nil, err
			}
		}
		note, err := reconcileOne(ctx, q, r, admin, giveBack)
		if err != nil {
			return nil, err
		}
		if note != nil {
			notes = append(notes, *note)
		}
	}
	return notes, nil
}

func skipAdminGrant(role string) bool {
	return role == "" || strings.HasPrefix(role, "pg_") || role == instance.ServiceRole || isClusterRoleName(role)
}

// reconcileOne makes the grant of one role what the rule says; admin says whether the role is (or is about to be) an administrator. Without giveBack nothing is
// made and nothing is judged: only a grant that would be a cycle is removed.
func reconcileOne(ctx context.Context, q roleQuerier, role string, admin, giveBack bool) (*AdminGrantNote, error) {
	ident, err := sqlx.NewIdent(role)
	if err != nil {
		return nil, nil //nolint:nilerr // a role name that cannot be quoted here is none of ours
	}
	rows, err := q.Query(ctx, `SELECT g.rolname FROM pg_catalog.pg_auth_members am
		JOIN pg_catalog.pg_roles r ON r.oid = am.roleid JOIN pg_catalog.pg_roles m ON m.oid = am.member JOIN pg_catalog.pg_roles g ON g.oid = am.grantor
		WHERE r.rolname = $1 AND m.rolname = 'kingres_admin'`, role)
	if err != nil {
		return nil, err
	}
	grantors, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	comment, err := roleComment(ctx, q, role)
	if err != nil {
		return nil, err
	}
	marked := hasMarkerLine(comment)
	if admin {
		// the grant would be a cycle: it goes, whoever made it, and what kingresd took away is recorded so that it can be given back
		if err := revokeGrants(ctx, q, ident, grantors); err != nil {
			return nil, err
		}
		if len(grantors) > 0 && !marked {
			return nil, setMarker(ctx, q, ident, comment, true)
		}
		return nil, nil
	}
	if !giveBack {
		return nil, nil
	}
	if len(grantors) == 0 && !marked {
		return nil, nil // never a grant that kingresd did not take away
	}
	var dangerous bool
	if err := q.QueryRow(ctx, DangerousTargetSQL, DangerousPredefinedRoles, role).Scan(&dangerous); err != nil {
		return nil, err
	}
	if dangerous {
		// A dangerous role is not given the grant, and one that holds it loses it (narrowing only; the marker says that kingresd did it, so that the grant comes
		// back when the danger is gone and a sync or a cluster-role change of the role or of a group above it looks at it again).
		if len(grantors) > 0 {
			if err := revokeGrants(ctx, q, ident, grantors); err != nil {
				return nil, err
			}
			if !marked {
				if err := setMarker(ctx, q, ident, comment, true); err != nil {
					return nil, err
				}
			}
			return &AdminGrantNote{Role: role, Reason: "the role is dangerous (it has, or is a member of a role that has, the SUPERUSER, REPLICATION or BYPASSRLS attribute, or it can use a predefined role that reaches server files or programs): the grant it held was removed"}, nil
		}
		return &AdminGrantNote{Role: role, Reason: "the role is dangerous (it has, or is a member of a role that has, the SUPERUSER, REPLICATION or BYPASSRLS attribute, or it can use a predefined role that reaches server files or programs)"}, nil
	}
	if len(grantors) > 0 {
		if marked {
			return nil, setMarker(ctx, q, ident, comment, false) // it has the grant: nothing to give back
		}
		return nil, nil
	}
	if err := execQ(ctx, q, new(sqlx.Builder).Text("GRANT").ID(ident).Text("TO").ID(sqlx.MustIdent("kingres_admin")).
		Text("WITH ADMIN OPTION, INHERIT FALSE, SET FALSE")); err != nil {
		return nil, fmt.Errorf("making the administration grant of a role: %w", pgReason(err))
	}
	return nil, setMarker(ctx, q, ident, comment, false)
}

func revokeGrants(ctx context.Context, q roleQuerier, ident sqlx.Ident, grantors []string) error {
	for _, g := range grantors {
		// The grantor is a name from the catalog and any name is quoted here (the quoting of sqlx refuses names with control characters, and a grantor that
		// someone made must not stop a sync). The grant that kingresd makes itself has the service role as its grantor, createRole's the signed-in actor.
		sql := "REVOKE " + ident.String() + ` FROM "kingres_admin" GRANTED BY ` + pgx.Identifier{g}.Sanitize()
		if _, err := q.Exec(ctx, sql); err != nil {
			return fmt.Errorf("removing the administration grant of a role: %w", pgReason(err))
		}
	}
	return nil
}

func roleComment(ctx context.Context, q roleQuerier, role string) (string, error) {
	var comment string
	err := q.QueryRow(ctx, `SELECT coalesce(pg_catalog.shobj_description(oid, 'pg_authid'), '') FROM pg_catalog.pg_roles WHERE rolname = $1`, role).Scan(&comment)
	return comment, err
}

// The marker is one whole line of the comment of the role: a comment that only mentions the text in a sentence has none, and the other lines of the comment are
// the operator's, kept as they are.
func hasMarkerLine(comment string) bool {
	for _, l := range strings.Split(comment, "\n") {
		if l == adminGrantMarker {
			return true
		}
	}
	return false
}

// withMarker adds the marker line to a comment (as its last line) or removes the marker line; the text of the others is not touched.
func withMarker(comment string, on bool) string {
	var kept []string
	for _, l := range strings.Split(comment, "\n") {
		if l != adminGrantMarker {
			kept = append(kept, l)
		}
	}
	rest := strings.Join(kept, "\n")
	if !on {
		return rest
	}
	if comment == "" {
		return adminGrantMarker
	}
	if hasMarkerLine(comment) {
		return comment
	}
	return comment + "\n" + adminGrantMarker
}

// setMarker adds the marker to the comment of the role, or removes it (the comment is dropped when nothing else is left).
func setMarker(ctx context.Context, q roleQuerier, role sqlx.Ident, comment string, on bool) error {
	next := withMarker(comment, on)
	b := new(sqlx.Builder).Text("COMMENT ON ROLE").ID(role).Text("IS")
	if next == "" {
		b.Text("NULL")
	} else {
		b.Lit(next)
	}
	if err := execQ(ctx, q, b); err != nil {
		return fmt.Errorf("recording the administration grant of a role: %w", pgReason(err))
	}
	return nil
}

func isClusterRoleName(n string) bool {
	for _, r := range ClusterRoles {
		if r == n {
			return true
		}
	}
	return false
}

// MarkAdminGrantSuspended records, for a role that createRole makes an administrator at once (so it has no grant to take away), that kingresd chose not to make the
// grant: the role is one that the API made, and the grant is given back when it stops being an administrator.
func MarkAdminGrantSuspended(ctx context.Context, q roleQuerier, role string) error {
	ident, err := sqlx.NewIdent(role)
	if err != nil {
		return err
	}
	comment, err := roleComment(ctx, q, role)
	if err != nil {
		return err
	}
	if hasMarkerLine(comment) {
		return nil
	}
	return setMarker(ctx, q, ident, comment, true)
}
