// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

type countingRoles struct{ asked []string }

func (r *countingRoles) Revoke(context.Context, string) {}

func (r *countingRoles) Connect(_ context.Context, db, _ string) (*pgx.Conn, error) {
	r.asked = append(r.asked, db)
	return nil, errors.New("no server here")
}

// No request of a client opens a role session in a database that the control plane keeps for itself: every way in answers that the database does not exist and asks
// for no connection. The control plane's own session of an import or a transfer still does.
func TestRoleSessionsAreRefusedInTheDatabasesOfTheControlPlane(t *testing.T) {
	ctx := context.Background()
	roles := &countingRoles{}
	o := &Ops{Roles: roles}
	gone := func(way, db string, err error) {
		t.Helper()
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.NotFound || p.Detail != "The database does not exist." {
			t.Errorf("%s of %s: %v", way, db, err)
		}
	}
	for _, db := range []string{"kingres_system", "kingres_transfer_1_00112233", "kingres_import_1_00112233", "kingres_clone_1_00112233", "kingres_snap_1_00112233"} {
		gone("asRole", db, o.asRole(ctx, db, "u", func(pgx.Tx) error { return nil }))
		_, err := o.ExecuteQuery(ctx, "u", api.QueryRequest{Database: db, SQL: "select 1"})
		gone("the console query", db, err)
		_, err = o.roleConn(ctx, db, "u")
		gone("roleConn (export and import)", db, err)
		_, err = o.dbRoleConn(ctx, db, "u")
		gone("dbRoleConn (database export)", db, err)
		_, err = o.ConnectClient(ctx, db, "u")
		gone("ConnectClient (restore)", db, err)
	}
	if len(roles.asked) != 0 {
		t.Fatalf("connections were asked for: %v", roles.asked)
	}
	if _, err := o.importRoleConn(ctx, "kingres_import_1_00112233", "u"); err == nil || len(roles.asked) != 1 {
		t.Fatalf("the import's own session: %v %v", err, roles.asked)
	}
}
