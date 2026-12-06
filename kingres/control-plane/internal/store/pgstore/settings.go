// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// dbSetting is a row of kingres_cp.database_setting: what the control plane
// recorded when it created or changed a database.
type dbSetting struct {
	name       string
	sharding   bool
	bucketCnt  *int
	durability string
	ledgerMode string
	digest     *int
	createdAt  time.Time
	createdBy  string
	// approx* are the approximate-aggregates setting (migration 35).
	approxEnabled  bool
	approxDistinct string
	approxRate     *float64
}

// dbSettings reads the recorded settings by database name. Without the
// system schema (a node that is not set up) the map is empty.
func (s *Store) dbSettings(ctx context.Context) (map[string]dbSetting, error) {
	out := map[string]dbSetting{}
	p, err := s.pool(ctx, "")
	if err != nil {
		return out, err
	}
	ok, err := s.regclassExists(ctx, p, "kingres_cp.database_setting")
	if err != nil || !ok {
		return out, err
	}
	rows, err := p.Query(ctx, `SELECT database_name, sharding_enabled, bucket_count, durability, ledger_mode,
		ledger_digest_interval, created_at, created_by, approx_enabled, approx_count_distinct, approx_error_rate FROM kingres_cp.database_setting`)
	if err != nil {
		return out, s.wrap("reading kingres_cp.database_setting", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (dbSetting, error) {
		var d dbSetting
		return d, r.Scan(&d.name, &d.sharding, &d.bucketCnt, &d.durability, &d.ledgerMode, &d.digest, &d.createdAt, &d.createdBy, &d.approxEnabled, &d.approxDistinct, &d.approxRate)
	})
	if err != nil {
		return out, s.wrap("reading kingres_cp.database_setting", err)
	}
	for _, d := range list {
		d.createdAt = d.createdAt.UTC()
		out[d.name] = d
	}
	return out, nil
}

// dbAdoptions reads how the databases that were adopted came under the control plane (kingres_cp.database_adoption, migration 0990, a placeholder number), by
// database name. A system schema without the table (an older one) gives an empty map.
func (s *Store) dbAdoptions(ctx context.Context) (map[string]api.DatabaseAdoptionRecord, error) {
	out := map[string]api.DatabaseAdoptionRecord{}
	p, err := s.pool(ctx, "")
	if err != nil {
		return out, err
	}
	ok, err := s.regclassExists(ctx, p, "kingres_cp.database_adoption")
	if err != nil || !ok {
		return out, err
	}
	rows, err := p.Query(ctx, `SELECT database_name, adopted_at, adopted_by, task_id FROM kingres_cp.database_adoption`)
	if err != nil {
		return out, s.wrap("reading kingres_cp.database_adoption", err)
	}
	type rec struct {
		name string
		r    api.DatabaseAdoptionRecord
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (rec, error) {
		var x rec
		return x, r.Scan(&x.name, &x.r.AdoptedAt, &x.r.AdoptedBy, &x.r.TaskID)
	})
	if err != nil {
		return out, s.wrap("reading kingres_cp.database_adoption", err)
	}
	for _, x := range list {
		x.r.AdoptedAt = x.r.AdoptedAt.UTC()
		out[x.name] = x.r
	}
	return out, nil
}
