// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package importdb is the one rule that says which database is a private database of the cluster's own tasks, and the one list of the databases that a walk over
// the databases of the cluster (the failover and the registration of the standbys in the catalogs, the weight and the drain of a server, the rebalance, the monitor,
// the export collector) visits.
//
// A private database is the working copy of a task that is not a database of the clients yet, or never is: the private database of an import (Prefix), the copy that a
// clone is made in (ClonePrefix), a snapshot of a database (SnapshotPrefix) and the copy of an incoming transfer (TransferPrefix, phase 24). A database is one of them
// only when all three of these hold: its name starts with one of the four prefixes, its comment is the marker that is made from its name (Marker), and its owner is
// the service role, the role of the connection that asks (the role that makes the database and the only one that may drop it). The name and the marker are made from
// the id of the task and a nonce that is in the name, so a role with CREATEDB can write both; it cannot be the owner.
package importdb

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The four prefixes of the private databases. A name of a database that a client chooses never starts with one of them (HasPrefix is the check).
const (
	// Prefix is the start of the name of the database that an import works in; the rest is the id of the task and the nonce.
	Prefix = "kingres_import_"
	// ClonePrefix is the start of the name of the database that a clone is made in (phase 23).
	ClonePrefix = "kingres_clone_"
	// SnapshotPrefix is the start of the name of a snapshot of a database (phase 23).
	SnapshotPrefix = "kingres_snap_"
	// TransferPrefix is the start of the name of the database that an incoming transfer works in (phase 24).
	TransferPrefix = "kingres_transfer_"
)

// kinds maps each prefix to the start of its marker. The marker of a private database is this start and the part of the name after the prefix.
var kinds = []struct{ prefix, marker string }{
	{Prefix, "kingres-import:"},
	{ClonePrefix, "kingres-clone:"},
	{SnapshotPrefix, "kingres-snap:"},
	{TransferPrefix, "kingres-transfer:"},
}

// Prefixes returns the four prefixes, for the checks that refuse a name that a client chooses and for the tests.
func Prefixes() []string {
	out := make([]string, len(kinds))
	for i, k := range kinds {
		out[i] = k.prefix
	}
	return out
}

// HasPrefix says whether a name starts with one of the four private prefixes. It is the name only: a database is private (IsPrivate) when its marker and its owner
// agree too.
func HasPrefix(name string) bool {
	for _, k := range kinds {
		if strings.HasPrefix(name, k.prefix) {
			return true
		}
	}
	return false
}

// Marker is the comment that marks a private database as the one that a task made: its name already says which task it is. A name that has none of the four prefixes
// has the marker of an import (the rule of 0.2.0: a name that does not start with Prefix is never private, so the marker of such a name is never matched).
func Marker(priv string) string {
	for _, k := range kinds {
		if strings.HasPrefix(priv, k.prefix) {
			return k.marker + strings.TrimPrefix(priv, k.prefix)
		}
	}
	return kinds[0].marker + priv
}

// IsPrivate says whether a database is a private database of the cluster's tasks: the name (one of the four prefixes), the marker as its comment and the owner
// (ownedByService: the owner is the service role) all match. A database that a client made under a prefix, or that carries the comment of a task under another name,
// is a database like any other.
func IsPrivate(name, comment string, ownedByService bool) bool {
	return ownedByService && HasPrefix(name) && comment == Marker(name)
}

// ListSQL lists, for every database that is not a template and accepts connections, its name, its comment and whether the connection's role owns it.
const ListSQL = `SELECT d.datname::pg_catalog.text, coalesce(pg_catalog.shobj_description(d.oid, 'pg_database'), ''), pg_catalog.pg_get_userbyid(d.datdba) = current_user
	FROM pg_catalog.pg_database d WHERE NOT d.datistemplate AND d.datallowconn ORDER BY d.datname`

// List returns the databases that a walk visits, in the order of their names: every database that is not a template and accepts connections, except the private
// databases of imports (one that runs, and one that failed and was kept). c must be the connection of the service role.
//
// A walk that changes something (the flag or the weight of a server, the follow-up of a failover, a rebalance) uses List: the catalog of a private database is the
// task's own, and it is stale for ever once the task has failed and the database is kept. A walk that only reads and must not miss anything (the check that a drained
// server owns no bucket) uses ListAll.
func List(ctx context.Context, c *pgx.Conn) ([]string, error) {
	names, _, err := ListAll(ctx, c)
	return names, err
}

// ListAll returns the databases of List, and the private databases of imports apart, both in the order of their names.
func ListAll(ctx context.Context, c *pgx.Conn) (names, private []string, err error) {
	rows, err := c.Query(ctx, ListSQL)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n, comment string
		var mine bool
		if err := rows.Scan(&n, &comment, &mine); err != nil {
			return nil, nil, err
		}
		if IsPrivate(n, comment, mine) {
			private = append(private, n)
			continue
		}
		names = append(names, n)
	}
	return names, private, rows.Err()
}
