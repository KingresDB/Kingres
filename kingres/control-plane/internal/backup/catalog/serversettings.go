// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// KeyServerSettings is the row of cluster_setting that holds the per-server overrides of the settings (design 7): one document, a map from the name of a server to its override.
const KeyServerSettings = "backup.serverSettings"

// LoadServerOverrides reads the overrides of every server; a missing row is no override.
func LoadServerOverrides(ctx context.Context, db DB) (map[string]settings.ServerOverride, error) {
	var raw []byte
	err := db.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, KeyServerSettings).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return map[string]settings.ServerOverride{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", KeyServerSettings, err)
	}
	out := map[string]settings.ServerOverride{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("reading %s: %w", KeyServerSettings, err)
	}
	return out, nil
}

// PatchServerOverride lays a PUT body over the override of one server (settings.MergeServer: a number sets, null removes), validates it against the settings of the cluster
// and stores it, in one transaction that locks the row. An override that is empty afterwards is removed. It returns the override and the whole document.
func PatchServerOverride(ctx context.Context, tx pgx.Tx, server string, patch []byte) (settings.ServerOverride, map[string]settings.ServerOverride, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('kingres_cp.backup.serverSettings')::bigint)`); err != nil {
		return settings.ServerOverride{}, nil, err
	}
	base, err := LoadSettings(ctx, tx)
	if err != nil {
		return settings.ServerOverride{}, nil, err
	}
	all, err := LoadServerOverrides(ctx, tx)
	if err != nil {
		return settings.ServerOverride{}, nil, err
	}
	next, err := settings.MergeServer(all[server], patch, base)
	if err != nil {
		return settings.ServerOverride{}, nil, err
	}
	if next.Empty() {
		delete(all, server)
	} else {
		all[server] = next
	}
	if err := writeJSON(ctx, tx, KeyServerSettings, all); err != nil {
		return settings.ServerOverride{}, nil, err
	}
	return next, all, nil
}
