// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// ensureTargetSchemas makes the schemas of the target tables on every server that holds data of the database: a table of a PostgreSQL source is mostly in public, but a
// MySQL database or an Oracle user is a schema that the target does not have yet, and the router carries a table to the servers that hold it, not the schema it lives in.
func (d *Driver) ensureTargetSchemas(ctx context.Context, m cdcstore.Mirror, recs []cdcstore.TableRecord) error {
	seen := map[string]bool{}
	var stmts []string
	for _, r := range recs {
		if r.State == "excluded" || r.State == "released" || r.TargetSchema == "" || r.TargetSchema == "public" || seen[r.TargetSchema] {
			continue
		}
		seen[r.TargetSchema] = true
		sch, err := sqlx.NewIdent(r.TargetSchema)
		if err != nil {
			return problem.New(problem.Conflict, "The schema name "+r.TargetSchema+" cannot be made.")
		}
		svc, err := sqlx.NewIdent(d.ServiceRole)
		if err != nil {
			return err
		}
		// no grant to PUBLIC: the schema is the service role's and the applier role gets its USAGE from the guard; the owner that the finish names gets USAGE at the finish
		// (ownerSchemaUsage), and nobody else is given a way in
		stmts = append(stmts, "CREATE SCHEMA IF NOT EXISTS "+sch.String()+" AUTHORIZATION "+svc.String())
	}
	if len(stmts) == 0 {
		return nil
	}
	servers, err := d.Nodes.Servers(ctx, m.Database)
	if err != nil {
		return err
	}
	for _, srv := range servers {
		if err := d.Nodes.Exec(ctx, m.Database, srv, stmts); err != nil {
			return fmt.Errorf("the schemas of the target on %s: %w", srv, err)
		}
	}
	return nil
}

// ownerSchemaUsage is the statement that gives the owner named at the finish the right to look a name up in a schema that the preparation made (the service role owns it): the
// narrowest grant that lets the owner reach its tables, and only on a schema that is the service role's and on a server that has the role. A schema that somebody else made
// (an existing schema of the target) is not touched.
func ownerSchemaUsage(schema, serviceRole, owner string) (string, error) {
	sch, err := sqlx.NewIdent(schema)
	if err != nil {
		return "", err
	}
	own, err := sqlx.NewIdent(owner)
	if err != nil {
		return "", err
	}
	svcLit, err := sqlx.QuoteLiteral(serviceRole)
	if err != nil {
		return "", err
	}
	schLit, err := sqlx.QuoteLiteral(schema)
	if err != nil {
		return "", err
	}
	ownLit, err := sqlx.QuoteLiteral(owner)
	if err != nil {
		return "", err
	}
	grant, err := sqlx.QuoteLiteral("GRANT USAGE ON SCHEMA " + sch.String() + " TO " + own.String())
	if err != nil {
		return "", err
	}
	return "DO $kg$ BEGIN IF EXISTS (SELECT 1 FROM pg_catalog.pg_namespace n JOIN pg_catalog.pg_roles r ON r.oid = n.nspowner WHERE n.nspname = " + schLit + " AND r.rolname = " + svcLit +
		") AND EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = " + ownLit + ") THEN EXECUTE " + grant + "; END IF; END $kg$", nil
}

// grantOwnerSchemaUsage runs ownerSchemaUsage on every server for each schema of the released tables.
func (d *Driver) grantOwnerSchemaUsage(ctx context.Context, m cdcstore.Mirror, servers []string, recs []cdcstore.TableRecord, owner string) error {
	seen := map[string]bool{}
	var stmts []string
	for _, r := range recs {
		if r.State == "excluded" || r.TargetSchema == "" || r.TargetSchema == "public" || seen[r.TargetSchema] {
			continue
		}
		seen[r.TargetSchema] = true
		st, err := ownerSchemaUsage(r.TargetSchema, d.ServiceRole, owner)
		if err != nil {
			return err
		}
		stmts = append(stmts, st)
	}
	if len(stmts) == 0 {
		return nil
	}
	for _, srv := range servers {
		if err := d.Nodes.Exec(ctx, m.Database, srv, stmts); err != nil {
			return fmt.Errorf("the schema right of the owner on %s: %w", srv, err)
		}
	}
	return nil
}
