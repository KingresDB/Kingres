// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// SysFunc runs f on a service connection to the system database.
type SysFunc func(ctx context.Context, f func(c *pgx.Conn) error) error

// PGStore is the Store in kingres_cp (migration 0058): one row per database and one row for the kill switch. Only the manager leader writes; the leader's own
// lock per database (Service.dbLock) orders the changes of a process, and the engine's one-task-per-subject rule orders a task against another task.
type PGStore struct{ Sys SysFunc }

const dbCols = `database_name, mode, scope, cluster_ready, gap_reason, catalog_version, expected_hash, gap_gen, primaries, updated_at, updated_by`

func scanState(r pgx.Row) (DBState, error) {
	var s DBState
	var mode, scope string
	var prim []byte
	if err := r.Scan(&s.Database, &mode, &scope, &s.ClusterReady, &s.GapReason, &s.CatalogVersion, &s.ExpectedHash, &s.GapGen, &prim, &s.UpdatedAt, &s.UpdatedBy); err != nil {
		return s, err
	}
	if len(prim) > 0 {
		var m map[string]int32
		if err := json.Unmarshal(prim, &m); err != nil {
			return s, err
		}
		s.Primaries = make(map[int32]int32, len(m))
		for k, v := range m {
			n, err := strconv.ParseInt(k, 10, 32)
			if err != nil {
				return s, err
			}
			s.Primaries[int32(n)] = v
		}
	}
	s.Mode, s.Scope = Mode(mode), Scope(scope)
	return s, nil
}

// Get implements Store.
func (p PGStore) Get(ctx context.Context, db string) (DBState, error) {
	out := zeroState(db)
	err := p.Sys(ctx, func(c *pgx.Conn) error {
		s, err := scanState(c.QueryRow(ctx, `SELECT `+dbCols+` FROM kingres_cp.av_database WHERE database_name = $1`, db))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = s
		return nil
	})
	return out, err
}

// Put implements Store.
func (p PGStore) Put(ctx context.Context, s DBState) error {
	return p.Sys(ctx, func(c *pgx.Conn) error {
		_, err := c.Exec(ctx, `INSERT INTO kingres_cp.av_database (`+dbCols+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			ON CONFLICT (database_name) DO UPDATE SET mode = EXCLUDED.mode, scope = EXCLUDED.scope, cluster_ready = EXCLUDED.cluster_ready,
				gap_reason = EXCLUDED.gap_reason, catalog_version = EXCLUDED.catalog_version, expected_hash = EXCLUDED.expected_hash,
				gap_gen = EXCLUDED.gap_gen, primaries = EXCLUDED.primaries, updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by`,
			s.Database, string(s.Mode), string(s.Scope), s.ClusterReady, s.GapReason, s.CatalogVersion, s.ExpectedHash, s.GapGen, primariesJSON(s.Primaries), orNow(s.UpdatedAt), s.UpdatedBy)
		return err
	})
}

func primariesJSON(m map[int32]int32) []byte {
	out := make(map[string]int32, len(m))
	for k, v := range m {
		out[strconv.Itoa(int(k))] = v
	}
	b, _ := json.Marshal(out)
	return b
}

func orNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now().UTC()
	}
	return t
}

// List implements Store.
func (p PGStore) List(ctx context.Context) ([]DBState, error) {
	var out []DBState
	err := p.Sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT `+dbCols+` FROM kingres_cp.av_database ORDER BY database_name`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			s, err := scanState(rows)
			if err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}

// Delete implements Store.
func (p PGStore) Delete(ctx context.Context, db string) error {
	return p.Sys(ctx, func(c *pgx.Conn) error {
		_, err := c.Exec(ctx, `DELETE FROM kingres_cp.av_database WHERE database_name = $1`, db)
		return err
	})
}

// Kill implements Store.
func (p PGStore) Kill(ctx context.Context) (KillState, error) {
	var k KillState
	err := p.Sys(ctx, func(c *pgx.Conn) error {
		var since *time.Time
		err := c.QueryRow(ctx, `SELECT active, since, by_actor FROM kingres_cp.av_kill WHERE singleton`).Scan(&k.Active, &since, &k.By)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if since != nil {
			k.Since = since.UTC()
		}
		return nil
	})
	return k, err
}

// PutKill implements Store.
func (p PGStore) PutKill(ctx context.Context, k KillState) error {
	return p.Sys(ctx, func(c *pgx.Conn) error {
		var since *time.Time
		if !k.Since.IsZero() {
			t := k.Since.UTC()
			since = &t
		}
		_, err := c.Exec(ctx, `INSERT INTO kingres_cp.av_kill (singleton, active, since, by_actor) VALUES (true, $1, $2, $3)
			ON CONFLICT (singleton) DO UPDATE SET active = EXCLUDED.active, since = EXCLUDED.since, by_actor = EXCLUDED.by_actor`, k.Active, since, k.By)
		return err
	})
}

var _ Store = PGStore{}
