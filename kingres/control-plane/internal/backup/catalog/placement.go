// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog

import (
	"context"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
)

// Placement says which primaries ran at the restore point on another server than now (restoreplan.Placement over the recorded switchovers and failovers), and names the
// servers of the cluster. The time of a move is that of its promotion; for the map group it is the start of the run, because the record of a promotion of the map group
// is written after it, when the system database answers again.
func Placement(ctx context.Context, db DB, point RestorePoint, groups []int, now map[int]string) (moved []restoreplan.MovedPrimary, uncertain []int, members []string, err error) {
	rows, err := db.Query(ctx, `SELECT group_id, CASE WHEN group_id = 0 THEN coalesce(started_at, promoted_at) ELSE promoted_at END, old_server, new_server
		FROM kingres_cp.failover_group WHERE promoted_at IS NOT NULL AND old_server <> '' AND new_server <> '' AND old_server <> new_server`)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	var moves []restoreplan.PrimaryMove
	for rows.Next() {
		var m restoreplan.PrimaryMove
		if err := rows.Scan(&m.Group, &m.At, &m.From, &m.To); err != nil {
			return nil, nil, nil, err
		}
		moves = append(moves, m)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}
	rows.Close()
	ids, err := db.Query(ctx, `SELECT server_id FROM kingres_cp.server ORDER BY 1`)
	if err != nil {
		return nil, nil, nil, err
	}
	defer ids.Close()
	for ids.Next() {
		var s string
		if err := ids.Scan(&s); err != nil {
			return nil, nil, nil, err
		}
		members = append(members, s)
	}
	moved, uncertain = restoreplan.Placement(point.TakenAt, groups, moves, now)
	return moved, uncertain, members, ids.Err()
}
