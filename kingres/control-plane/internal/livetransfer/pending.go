// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// SecretPending is the list of secret ids that may exist in the credential store without a row that names them (design section 27.2). The owner enters an id, committed,
// before it writes the secret; it leaves the list when the row names the secret or when the secret is gone. The sweep removes what no row names after a delay, so a crash,
// a failed commit or a failed removal never leaves a secret that nobody can find.
type SecretPending struct{ Records Records }

// Mark enters an id (again is not an error).
func (p SecretPending) Mark(ctx context.Context, id string, kind secretstore.Kind) error {
	if p.Records.Run == nil {
		return nil
	}
	return p.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.live_transfer_secret_pending (secret_id, kind) VALUES ($1, $2) ON CONFLICT (secret_id) DO NOTHING`, id, string(kind))
		return err
	})
}

// Clear takes ids off the list.
func (p SecretPending) Clear(ctx context.Context, ids ...string) error {
	if p.Records.Run == nil || len(ids) == 0 {
		return nil
	}
	return p.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.live_transfer_secret_pending WHERE secret_id = ANY ($1)`, ids)
		return err
	})
}

// PendingSecret is one entry of the list.
type PendingSecret struct {
	ID   string
	Kind secretstore.Kind
}

// Older lists the entries that were entered more than d ago and that no row names (an entry that a row names is taken off the list and not returned).
func (p SecretPending) Older(ctx context.Context, d time.Duration) ([]PendingSecret, error) {
	if p.Records.Run == nil {
		return nil, nil
	}
	var out []PendingSecret
	err := p.Records.Run(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.live_transfer_secret_pending p WHERE p.created_at < now() - make_interval(secs => $1) AND (
				EXISTS (SELECT 1 FROM kingres_cp.transfer_connection c WHERE c.secret_id = p.secret_id)
				OR EXISTS (SELECT 1 FROM kingres_cp.live_transfer t WHERE t.role_secret_id = p.secret_id OR t.progress ->> 'rotationSecretId' = p.secret_id))`, d.Seconds()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT secret_id, kind FROM kingres_cp.live_transfer_secret_pending WHERE created_at < now() - make_interval(secs => $1) ORDER BY created_at`, d.Seconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e PendingSecret
			var k string
			if err := rows.Scan(&e.ID, &k); err != nil {
				return err
			}
			e.Kind = secretstore.Kind(k)
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

// SweepSecrets removes the secrets on the list that no row names, through remove (which answers nil for a secret that is not there), and takes them off the list. A
// removal that fails stays on the list for the next pass; the error is returned for the log, by id only.
func SweepSecrets(ctx context.Context, p SecretPending, d time.Duration, remove func(ctx context.Context, e PendingSecret) error) (removed int, failed []string, err error) {
	due, err := p.Older(ctx, d)
	if err != nil {
		return 0, nil, err
	}
	for _, e := range due {
		if rerr := remove(ctx, e); rerr != nil {
			failed = append(failed, e.ID)
			continue
		}
		if cerr := p.Clear(ctx, e.ID); cerr != nil {
			failed = append(failed, e.ID)
			continue
		}
		removed++
	}
	return removed, failed, nil
}
