// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// snapshotsHoldingRole returns the ids of the snapshots of databases that hold objects of the role (phase 23, 12.2). A snapshot is a copy of a database made with
// CREATE DATABASE ... TEMPLATE, which copies the entries of pg_shdepend, so DROP ROLE fails while a snapshot of a database that the role owned or was granted on exists. The
// shared catalog is read from any database, and nobody can connect to the snapshot itself. The names are those of the private databases: kingres_snap_<id>_<nonce>.
func snapshotsHoldingRole(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, role string) ([]int64, error) {
	rows, err := q.Query(ctx, `SELECT DISTINCT d.datname FROM pg_catalog.pg_shdepend s
		JOIN pg_catalog.pg_database d ON d.oid = s.dbid
		WHERE s.refclassid = 'pg_catalog.pg_authid'::regclass
		  AND s.refobjid = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = $1)
		  AND left(d.datname, length($2::text)) = $2::text
		ORDER BY 1`, role, importdb.SnapshotPrefix)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, n := range names {
		if id, ok := snapshotIDOf(n); ok {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// snapshotIDOf reads the id out of the private name kingres_snap_<id>_<nonce>.
func snapshotIDOf(name string) (int64, bool) {
	rest, ok := strings.CutPrefix(name, importdb.SnapshotPrefix)
	if !ok {
		return 0, false
	}
	idPart, _, ok := strings.Cut(rest, "_")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(idPart, 10, 64)
	return id, err == nil
}

// roleHeldBySnapshots is the refusal of a role delete that names the snapshots (409), so that the administrator knows what to delete first.
func roleHeldBySnapshots(role string, ids []int64) *problem.Problem {
	list := make([]string, len(ids))
	for i, id := range ids {
		list[i] = strconv.FormatInt(id, 10)
	}
	return problem.New(problem.Conflict, fmt.Sprintf("Role %q cannot be dropped: snapshot %s of a database still holds objects of it. Delete the snapshot first (deleteDatabaseSnapshot), then drop the role.", role, strings.Join(list, ", ")))
}
