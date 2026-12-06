// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// PGRecords keeps the records in the table kingres_cp.secret_ref of the system database (migration 0097, a placeholder number). Run opens a transaction of the
// service role on the system database, as the other records of the control plane do.
type PGRecords struct {
	Run func(ctx context.Context, f func(tx pgx.Tx) error) error
}

const recordColumns = `secret_id, kind, owner_kind, owner_id, audience, active_generation, staged_generation, max_generation, binding_digest, version_token,
	staged_version_token, updated_at, updated_by, last_used_at, deleted, tombstone_generation, version`

func scanRecord(row pgx.Row) (Record, error) {
	var r Record
	var kind, aud string
	var last *time.Time
	if err := row.Scan(&r.ID, &kind, &r.OwnerKind, &r.OwnerID, &aud, &r.ActiveGen, &r.StagedGen, &r.MaxGen, &r.BindingDigest, &r.ActiveToken, &r.StagedToken,
		&r.UpdatedAt, &r.UpdatedBy, &last, &r.Deleted, &r.TombstoneGen, &r.Version); err != nil {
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

// Put implements RecordStore. A record that was never written (Version 0) is inserted; any other is updated only when the stored version is the one that the caller
// read (ErrConflict otherwise, so that a second leader or a second task cannot overwrite a newer record). The kind of a secret never changes, and last_used_at is
// written by Touch only.
func (p PGRecords) Put(ctx context.Context, r *Record) error {
	err := p.Run(ctx, func(tx pgx.Tx) error {
		var tag pgconn.CommandTag
		var err error
		if r.Version == 0 {
			tag, err = tx.Exec(ctx, `INSERT INTO kingres_cp.secret_ref (secret_id, kind, owner_kind, owner_id, audience, active_generation, staged_generation, max_generation,
				binding_digest, version_token, staged_version_token, updated_at, updated_by, deleted, tombstone_generation, version)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, 1) ON CONFLICT (secret_id) DO NOTHING`,
				r.ID, string(r.Kind), r.OwnerKind, r.OwnerID, string(r.Audience), r.ActiveGen, r.StagedGen, r.MaxGen, r.BindingDigest, r.ActiveToken, r.StagedToken,
				r.UpdatedAt, r.UpdatedBy, r.Deleted, r.TombstoneGen)
		} else {
			tag, err = tx.Exec(ctx, `UPDATE kingres_cp.secret_ref SET owner_kind = $3, owner_id = $4, active_generation = $5, staged_generation = $6, max_generation = $7,
				binding_digest = $8, version_token = $9, staged_version_token = $10, updated_at = $11, updated_by = $12, deleted = $13, tombstone_generation = $14,
				version = version + 1 WHERE secret_id = $1 AND kind = $2 AND version = $15`,
				r.ID, string(r.Kind), r.OwnerKind, r.OwnerID, r.ActiveGen, r.StagedGen, r.MaxGen, r.BindingDigest, r.ActiveToken, r.StagedToken,
				r.UpdatedAt, r.UpdatedBy, r.Deleted, r.TombstoneGen, r.Version)
		}
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
		return nil
	})
	if err == nil {
		r.Version++
	}
	return err
}

// Touch implements RecordStore: one UPDATE of last_used_at that cannot undo a deletion or a rotation.
func (p PGRecords) Touch(ctx context.Context, id string, at time.Time) error {
	return p.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.secret_ref SET last_used_at = $2 WHERE secret_id = $1 AND NOT deleted`, id, at)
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
