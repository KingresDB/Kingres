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
		stmts = append(stmts, "CREATE SCHEMA IF NOT EXISTS "+sch.String()+" AUTHORIZATION "+svc.String(),
			// as the schema public: the right to look a name up in it is everybody's, the tables stay bound by their own privileges, and the owner that the finish names can reach its tables
			"GRANT USAGE ON SCHEMA "+sch.String()+" TO PUBLIC")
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
