// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog

import (
	"context"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
)

// Placement says which primaries of a restore point ran on another server than now (restoreplan.Placement over the node catalogue and the recorded promotions), and
// names the servers of the cluster. The time of a recorded move is that of its promotion; for the map group it is the start of the run, because the record of a
// promotion of the map group is written after it, when the system database answers again.
func Placement(ctx context.Context, db DB, takenAt time.Time, primaries []restoreplan.PointNode, now map[int]string) (moved []restoreplan.MovedPrimary, uncertain []int, members []string, err error) {
	moves, err := primaryMoves(ctx, db)
	if err != nil {
		return nil, nil, nil, err
	}
	nodes, err := registeredNodes(ctx, db)
	if err != nil {
		return nil, nil, nil, err
	}
	rows, err := db.Query(ctx, `SELECT server_id FROM kingres_cp.server ORDER BY 1`)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, nil, nil, err
		}
		members = append(members, s)
	}
	moved, uncertain = restoreplan.Placement(takenAt, primaries, nodes, moves, now)
	return moved, uncertain, members, rows.Err()
}

func primaryMoves(ctx context.Context, db DB) ([]restoreplan.PrimaryMove, error) {
	rows, err := db.Query(ctx, `SELECT group_id, CASE WHEN group_id = 0 THEN coalesce(started_at, promoted_at) ELSE promoted_at END, old_server, new_server
		FROM kingres_cp.failover_group WHERE promoted_at IS NOT NULL AND old_server <> '' AND new_server <> '' AND old_server <> new_server`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var moves []restoreplan.PrimaryMove
	for rows.Next() {
		var m restoreplan.PrimaryMove
		if err := rows.Scan(&m.Group, &m.At, &m.From, &m.To); err != nil {
			return nil, err
		}
		moves = append(moves, m)
	}
	return moves, rows.Err()
}

// registeredNodes reads the node catalogue; a system database without the sharding extension has none.
func registeredNodes(ctx context.Context, db DB) (map[int]restoreplan.RegisteredNode, error) {
	var has bool
	if err := db.QueryRow(ctx, `SELECT to_regclass('kingres.node') IS NOT NULL`).Scan(&has); err != nil || !has {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT node_id, group_id, host FROM kingres.node`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]restoreplan.RegisteredNode{}
	for rows.Next() {
		var id int
		var n restoreplan.RegisteredNode
		if err := rows.Scan(&id, &n.Group, &n.Host); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}
