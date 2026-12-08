// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
)

// ReadSlots reads the replication slots of one group primary for the keeper: the retained WAL is the distance from the slot's restart position to the
// current WAL position (RetainedWAL's rule: never negative), the slot is active while a walsender uses it, and a slot that PostgreSQL has invalidated
// (wal_status 'lost') counts as holding nothing but is still listed, so that its absence is not taken for a missing slot. server and group are the
// identity of the primary that q is connected to.
func ReadSlots(ctx context.Context, q Querier, server string, group int) ([]SlotInfo, error) {
	rows, err := q.Query(ctx, `SELECT slot_name, slot_type = 'logical', active,
			CASE WHEN restart_lsn IS NULL OR wal_status = 'lost' THEN 0
			     ELSE greatest(0, pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn))::bigint END
		FROM pg_catalog.pg_replication_slots ORDER BY slot_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SlotInfo
	for rows.Next() {
		s := SlotInfo{Server: server, Group: group}
		if err := rows.Scan(&s.Name, &s.Logical, &s.Active, &s.RetainedBytes); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
