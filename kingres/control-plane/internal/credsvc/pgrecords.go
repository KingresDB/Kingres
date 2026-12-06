// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// PGRecords keeps the records in the table kingres_cp.secret_ref of the system database (migration 0097, a placeholder number). Run opens a transaction of the
// service role on the system database, as the other records of the control plane do.
type PGRecords struct {
	Run func(ctx context.Context, f func(tx pgx.Tx) error) error
}

const recordColumns = `secret_id, kind, owner_kind, owner_id, audience, active_generation, staged_generation, max_generation, binding_digest, version_token,
	staged_version_token, updated_at, updated_by, last_used_at, deleted, tombstone_generation`

func scanRecord(row pgx.Row) (Record, error) {
	var r Record
	var kind, aud string
	var last *time.Time
	if err := row.Scan(&r.ID, &kind, &r.OwnerKind, &r.OwnerID, &aud, &r.ActiveGen, &r.StagedGen, &r.MaxGen, &r.BindingDigest, &r.ActiveToken, &r.StagedToken,
		&r.UpdatedAt, &r.UpdatedBy, &last, &r.Deleted, &r.TombstoneGen); err != nil {
		return Record{}, err
	}
	r.Kind, r.Audience = secretstore.Kind(kind), secretstore.Audience(aud)
	if last != nil {
		r.LastUsedAt = *last
	}
	return r, nil
}

// Get implements RecordStore.
func (p PGRecords) Get(ctx context.Context, id string) (Record, bool, error) {
	var out Record
	err := p.Run(ctx, func(tx pgx.Tx) error {
		r, err := scanRecord(tx.QueryRow(ctx, "SELECT "+recordColumns+" FROM kingres_cp.secret_ref WHERE secret_id = $1", id))
		out = r
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, false, nil
	}
	return out, err == nil, err
}

// Put implements RecordStore: an insert, or an update of every column but the id and the kind (a secret never changes its kind).
func (p PGRecords) Put(ctx context.Context, r Record) error {
	var last *time.Time
	if !r.LastUsedAt.IsZero() {
		last = &r.LastUsedAt
	}
	return p.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.secret_ref (`+recordColumns+`)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
			ON CONFLICT (secret_id) DO UPDATE SET owner_kind = $3, owner_id = $4, active_generation = $6, staged_generation = $7, max_generation = $8,
				binding_digest = $9, version_token = $10, staged_version_token = $11, updated_at = $12, updated_by = $13, last_used_at = $14, deleted = $15,
				tombstone_generation = $16
			WHERE kingres_cp.secret_ref.kind = $2`,
			r.ID, string(r.Kind), r.OwnerKind, r.OwnerID, string(r.Audience), r.ActiveGen, r.StagedGen, r.MaxGen, r.BindingDigest, r.ActiveToken, r.StagedToken,
			r.UpdatedAt, r.UpdatedBy, last, r.Deleted, r.TombstoneGen)
		return err
	})
}

// List implements RecordStore.
func (p PGRecords) List(ctx context.Context) ([]Record, error) {
	var out []Record
	err := p.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT "+recordColumns+" FROM kingres_cp.secret_ref ORDER BY secret_id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanRecord(rows)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

var _ RecordStore = PGRecords{}

// RolesThatCanReadTheStore lists the database roles that can read the files of the store because the instances run as the operating-system user of the control
// plane (design 6.7): a superuser, or a member of pg_read_server_files, pg_write_server_files or pg_execute_server_program, other than the role named in exclude
// (the role of the service itself) and than the predefined roles themselves (their names start with pg_).
func RolesThatCanReadTheStore(ctx context.Context, tx pgx.Tx, exclude string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT rolname FROM pg_catalog.pg_roles r WHERE r.rolname <> $1 AND left(r.rolname, 3) <> 'pg_'
		AND (r.rolsuper OR pg_catalog.pg_has_role(r.oid, 'pg_read_server_files', 'MEMBER') OR pg_catalog.pg_has_role(r.oid, 'pg_write_server_files', 'MEMBER')
			OR pg_catalog.pg_has_role(r.oid, 'pg_execute_server_program', 'MEMBER'))
		ORDER BY rolname`, exclude)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// MapGroupHosts lists the servers that host an instance of the map group, from the sharding catalog; none when the database has no catalog.
func MapGroupHosts(ctx context.Context, tx pgx.Tx) ([]string, error) {
	var has bool
	if err := tx.QueryRow(ctx, `SELECT pg_catalog.to_regclass('kingres.node') IS NOT NULL`).Scan(&has); err != nil || !has {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT host FROM kingres.node WHERE group_id = 0 ORDER BY host`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
