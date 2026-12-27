// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// ClientDatabase refuses, with the answer for a database that does not exist, the databases that the control plane keeps for itself: the system database and the
// private databases of imports, clones, snapshots and incoming transfers. No request of a client opens a session of a role in one of them.
func ClientDatabase(name string) error {
	if name == sysdb.Database || importdb.HasPrefix(name) {
		return problem.New(problem.NotFound, "The database does not exist.")
	}
	return nil
}

// ConnectClient opens the session of a role that a request of a client asked for.
func (o *Ops) ConnectClient(ctx context.Context, db, role string) (*pgx.Conn, error) {
	if err := ClientDatabase(db); err != nil {
		return nil, err
	}
	return o.Roles.Connect(ctx, db, role)
}
