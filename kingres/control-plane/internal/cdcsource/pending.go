// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcsource

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// Pending is the list of the ids of secrets that may exist without a row that names them (the table cdc_secret_pending). An id is entered before the secret is written; it leaves
// the list when the row names the secret or when the secret is removed. The sweep removes what no row names after a delay, so a crash, a failed commit or a failed removal never
// leaves a secret that nobody can find. The zero value keeps none.
type Pending struct{ Records cdcstore.Records }

// Mark enters an id (again is not an error).
func (p Pending) Mark(ctx context.Context, id string) error {
	if p.Records.Run == nil {
		return nil
	}
	return p.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cdc_secret_pending (secret_id) VALUES ($1) ON CONFLICT (secret_id) DO NOTHING`, id)
		return err
	})
}

// Clear takes ids off the list.
func (p Pending) Clear(ctx context.Context, ids ...string) error {
	if p.Records.Run == nil || len(ids) == 0 {
		return nil
	}
	return p.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.cdc_secret_pending WHERE secret_id = ANY ($1)`, ids)
		return err
	})
}

// Older lists the ids that are older than d and that no source names (an id that a source names is taken off the list instead).
func (p Pending) Older(ctx context.Context, d time.Duration) ([]string, error) {
	if p.Records.Run == nil {
		return nil, nil
	}
	var out []string
	err := p.Records.Run(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.cdc_secret_pending p WHERE p.created_at < now() - make_interval(secs => $1)
			AND EXISTS (SELECT 1 FROM kingres_cp.cdc_source s WHERE s.secret_id = p.secret_id)`, d.Seconds()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT secret_id FROM kingres_cp.cdc_secret_pending WHERE created_at < now() - make_interval(secs => $1) ORDER BY created_at`, d.Seconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

// Sweep removes the secrets on the list that no source names, through remove (which answers nil for a secret that is not there), and takes them off the list. A removal that
// fails stays on the list; its id is returned for the log.
func Sweep(ctx context.Context, p Pending, d time.Duration, remove func(ctx context.Context, id string) error) (removed int, failed []string, err error) {
	due, err := p.Older(ctx, d)
	if err != nil {
		return 0, nil, err
	}
	for _, id := range due {
		if rerr := remove(ctx, id); rerr != nil {
			failed = append(failed, id)
			continue
		}
		if cerr := p.Clear(ctx, id); cerr != nil {
			failed = append(failed, id)
			continue
		}
		removed++
	}
	return removed, failed, nil
}
