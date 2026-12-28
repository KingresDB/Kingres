// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
)

// NetworkInForce reads the network access rules that the system database stores now; nil when none were ever stored.
func NetworkInForce(ctx context.Context, db DB) (*restorestate.NetworkSnapshot, error) {
	n := &restorestate.NetworkSnapshot{}
	err := db.QueryRow(ctx, `SELECT revision, tls_required, updated_by FROM kingres_cp.network_revision`).Scan(&n.Revision, &n.TLSRequired, &n.UpdatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT rule FROM kingres_cp.network_rule WHERE revision = $1 ORDER BY position`, n.Revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r []byte
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		n.Rules = append(n.Rules, json.RawMessage(r))
	}
	return n, rows.Err()
}
