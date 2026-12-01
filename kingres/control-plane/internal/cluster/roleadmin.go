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
// the role in kingres_admin, so a role is either an administrator (a member of kingres_admin, directly or through another role) and is managed by the service role,
// or it carries the grant. The rule is kept by ReconcileAdminOption on every server, wherever memberships are applied, so that a server that never saw the
// grant (it is not part of the memberships a role sync sends) or saw it at another time converges.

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

// adminReachable is the SQL that says whether a role is kingres_admin or a member of it, directly or through other roles (any membership edge: PostgreSQL refuses a
// cycle whatever the options).
const adminReachableSQL = `WITH RECURSIVE g(member) AS (
    SELECT a.member FROM pg_catalog.pg_auth_members a WHERE a.roleid = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = 'kingres_admin')
  UNION
    SELECT a.member FROM pg_catalog.pg_auth_members a JOIN g ON a.roleid = g.member)
SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname = $1 AND (r.rolname = 'kingres_admin' OR r.oid IN (SELECT member FROM g)))`

// ReconcileAdminOption makes the administration grant of role what the rule says. parents are the roles that role is about to become a member of (what a membership
// change is going to grant, so that the grant that would make a cycle goes first); nil for a role that is not changing. Idempotent. It never touches kingres_admin,
// the other cluster roles, the service role, a superuser or a role of PostgreSQL, and nothing for a role that does not exist or an instance without kingres_admin.
func ReconcileAdminOption(ctx context.Context, q roleQuerier, role string, parents []string) error {
	if role == "" || strings.HasPrefix(role, "pg_") || role == instance.ServiceRole || isClusterRoleName(role) {
		return nil
	}
	ident, err := sqlx.NewIdent(role)
	if err != nil {
		return nil
	}
	var exists, super, adminExists bool
	if err := q.QueryRow(ctx, `SELECT COALESCE((SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = $1), false),
		EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = $1), EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'kingres_admin')`, role).Scan(&super, &exists, &adminExists); err != nil {
		return err
	}
	if !exists || super || !adminExists {
		return nil
	}
	admin := false
	if err := q.QueryRow(ctx, adminReachableSQL, role).Scan(&admin); err != nil {
		return err
	}
	for _, p := range parents {
		if admin {
			break
		}
		if err := q.QueryRow(ctx, adminReachableSQL, p).Scan(&admin); err != nil {
			return err
		}
	}
	rows, err := q.Query(ctx, `SELECT g.rolname, am.admin_option, am.inherit_option, am.set_option FROM pg_catalog.pg_auth_members am
		JOIN pg_catalog.pg_roles r ON r.oid = am.roleid JOIN pg_catalog.pg_roles m ON m.oid = am.member JOIN pg_catalog.pg_roles g ON g.oid = am.grantor
		WHERE r.rolname = $1 AND m.rolname = 'kingres_admin'`, role)
	if err != nil {
		return err
	}
	type grant struct {
		grantor                string
		admin, inherit, setOpt bool
	}
	var have []grant
	for rows.Next() {
		var g grant
		if err := rows.Scan(&g.grantor, &g.admin, &g.inherit, &g.setOpt); err != nil {
			rows.Close()
			return err
		}
		have = append(have, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if admin {
		// an administrator is managed by the service role: the grant that would make a cycle goes, whoever made it
		for _, g := range have {
			gi, err := sqlx.NewIdent(g.grantor)
			if err != nil {
				return err
			}
			if err := execQ(ctx, q, new(sqlx.Builder).Text("REVOKE").ID(ident).Text("FROM").ID(sqlx.MustIdent("kingres_admin")).Text("GRANTED BY").ID(gi)); err != nil {
				return fmt.Errorf("removing the administration grant of a role: %w", pgReason(err))
			}
		}
		return nil
	}
	if len(have) > 0 {
		return nil
	}
	if err := execQ(ctx, q, new(sqlx.Builder).Text("GRANT").ID(ident).Text("TO").ID(sqlx.MustIdent("kingres_admin")).
		Text("WITH ADMIN OPTION, INHERIT FALSE, SET FALSE")); err != nil {
		return fmt.Errorf("making the administration grant of a role: %w", pgReason(err))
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

// ReconcileAdminOptions runs ReconcileAdminOption for every role of every writable instance of this server, once: a role that lost kingres_admin under 0.2.0 has no
// grant, and the next membership change would only heal that role. It runs at the start of a clustered server. A failure of one role is reported and does not stop
// the others.
func (s *Service) ReconcileAdminOptions(ctx context.Context) error {
	var first error
	for _, id := range s.WritableIDs() {
		c, err := s.InstanceConn(ctx, id, "postgres")
		if err != nil {
			if first == nil {
				first = fmt.Errorf("connecting to the instance: %w", err)
			}
			continue
		}
		rows, err := c.Query(ctx, `SELECT rolname FROM pg_catalog.pg_roles WHERE rolname !~ '^pg_' AND rolname <> $1 AND NOT rolsuper ORDER BY 1`, instance.ServiceRole)
		var names []string
		if err == nil {
			names, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err == nil {
			for _, n := range names {
				tx, terr := c.Begin(ctx)
				if terr != nil {
					err = terr
					break
				}
				if rerr := ReconcileAdminOption(ctx, tx, n, nil); rerr != nil {
					_ = tx.Rollback(context.WithoutCancel(ctx))
					if first == nil {
						first = rerr
					}
					continue
				}
				if cerr := tx.Commit(ctx); cerr != nil && first == nil {
					first = cerr
				}
			}
		}
		_ = c.Close(context.WithoutCancel(ctx))
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}
