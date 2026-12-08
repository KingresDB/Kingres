// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// SysFunc runs f with a service connection to the system database (the leader's).
type SysFunc func(ctx context.Context, f func(c *pgx.Conn) error) error

// PGStore is the Store in kingres_cp (migration 0056).
type PGStore struct {
	Sys SysFunc
	// OnWrite, when set, is called after the guard of every write transaction and before its statements (a test ends the process there).
	OnWrite func(kind string)
}

func (s PGStore) write(ctx context.Context, term scheduler.Term, kind string, f func(tx pgx.Tx) error) error {
	return s.Sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := term.Guard(ctx, tx); err != nil {
			return err
		}
		if s.OnWrite != nil {
			s.OnWrite(kind)
		}
		if err := f(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

func isUnique(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

const rowCols = `id, name, submission_url, monitor_url, vkey, operator, independent_of_log_operator, enabled, enabled_since, revision, created_by, created_at, updated_at`

func scanRow(row pgx.Row) (Row, error) {
	var r Row
	if err := row.Scan(&r.ID, &r.Name, &r.SubmissionURL, &r.MonitorURL, &r.VKey, &r.Operator, &r.Independent, &r.Enabled, &r.EnabledSince, &r.Revision, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return Row{}, err
	}
	r.CreatedAt, r.UpdatedAt = r.CreatedAt.UTC(), r.UpdatedAt.UTC()
	return r, nil
}

// Witnesses implements Store.
func (s PGStore) Witnesses(ctx context.Context) ([]Row, error) {
	var out []Row
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT `+rowCols+` FROM kingres_cp.ledger_witness ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanRow(rows)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// Witness implements Store.
func (s PGStore) Witness(ctx context.Context, id int64) (Row, error) {
	var r Row
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		r, err = scanRow(c.QueryRow(ctx, `SELECT `+rowCols+` FROM kingres_cp.ledger_witness WHERE id = $1`, id))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, ErrNotFound
	}
	return r, err
}

// Create implements Store.
func (s PGStore) Create(ctx context.Context, term scheduler.Term, r Row) (Row, error) {
	var out Row
	err := s.write(ctx, term, "create", func(tx pgx.Tx) error {
		var err error
		out, err = scanRow(tx.QueryRow(ctx, `INSERT INTO kingres_cp.ledger_witness
			(name, submission_url, monitor_url, vkey, operator, independent_of_log_operator, enabled, enabled_since, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, CASE WHEN $7 THEN now() END, $8) RETURNING `+rowCols,
			r.Name, r.SubmissionURL, r.MonitorURL, r.VKey, r.Operator, r.Independent, r.Enabled, r.CreatedBy))
		return err
	})
	if isUnique(err) {
		return Row{}, ErrExists
	}
	return out, err
}

// Update implements Store.
func (s PGStore) Update(ctx context.Context, term scheduler.Term, r Row, expect int64) (Row, error) {
	var out Row
	err := s.write(ctx, term, "update", func(tx pgx.Tx) error {
		var err error
		out, err = scanRow(tx.QueryRow(ctx, `UPDATE kingres_cp.ledger_witness SET
			name = $2, submission_url = $3, monitor_url = $4, operator = $5, independent_of_log_operator = $6,
			enabled_since = CASE WHEN $7 AND NOT enabled THEN now() WHEN NOT $7 THEN NULL ELSE enabled_since END,
			enabled = $7, revision = revision + 1, updated_at = now()
			WHERE id = $1 AND revision = $8 RETURNING `+rowCols,
			r.ID, r.Name, r.SubmissionURL, r.MonitorURL, r.Operator, r.Independent, r.Enabled, expect))
		if errors.Is(err, pgx.ErrNoRows) {
			var one int
			if e := tx.QueryRow(ctx, `SELECT 1 FROM kingres_cp.ledger_witness WHERE id = $1`, r.ID).Scan(&one); errors.Is(e, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return ErrConflict
		}
		return err
	})
	if isUnique(err) {
		return Row{}, ErrExists
	}
	return out, err
}

// Delete implements Store.
func (s PGStore) Delete(ctx context.Context, term scheduler.Term, id int64) error {
	return s.write(ctx, term, "delete", func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM kingres_cp.ledger_witness WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// Settings implements Store.
func (s PGStore) Settings(ctx context.Context) (Settings, error) {
	var st Settings
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		return c.QueryRow(ctx, `SELECT witness_threshold, witness_max_age_seconds, witness_max_skew_seconds, witness_assumed_colluding FROM kingres_cp.ledger_cluster`).
			Scan(&st.Threshold, &st.MaxAgeSeconds, &st.MaxSkewSeconds, &st.AssumedColluding)
	})
	return st, err
}

// SetSettings implements Store.
func (s PGStore) SetSettings(ctx context.Context, term scheduler.Term, st Settings) error {
	return s.write(ctx, term, "settings", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.ledger_cluster SET witness_threshold = $1, witness_max_age_seconds = $2, witness_max_skew_seconds = $3, witness_assumed_colluding = $4`,
			st.Threshold, st.MaxAgeSeconds, st.MaxSkewSeconds, st.AssumedColluding)
		return err
	})
}

// States implements Store.
func (s PGStore) States(ctx context.Context) ([]State, error) {
	var out []State
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT witness_id, log_id, cosigned_size, cosigned_at, last_attempt_at, last_error, refused, refusal, evidence
			FROM kingres_cp.ledger_witness_state ORDER BY witness_id, log_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var st State
			if err := rows.Scan(&st.WitnessID, &st.LogID, &st.CosignedSize, &st.CosignedAt, &st.LastAttemptAt, &st.LastError, &st.Refused, &st.Refusal, &st.Evidence); err != nil {
				return err
			}
			out = append(out, st)
		}
		return rows.Err()
	})
	return out, err
}

const putState = `INSERT INTO kingres_cp.ledger_witness_state (witness_id, log_id, cosigned_size, cosigned_at, last_attempt_at, last_error, refused, refusal, evidence)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	ON CONFLICT (witness_id, log_id) DO UPDATE SET cosigned_size = EXCLUDED.cosigned_size, cosigned_at = EXCLUDED.cosigned_at,
		last_attempt_at = EXCLUDED.last_attempt_at, last_error = EXCLUDED.last_error, refused = EXCLUDED.refused, refusal = EXCLUDED.refusal, evidence = EXCLUDED.evidence`

// lockRevision takes the row of the witness for share and checks its revision: a deleted witness is ErrNotFound, a changed one ErrConflict.
func lockRevision(ctx context.Context, tx pgx.Tx, id, rev int64) error {
	var cur int64
	err := tx.QueryRow(ctx, `SELECT revision FROM kingres_cp.ledger_witness WHERE id = $1 FOR SHARE`, id).Scan(&cur)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if cur != rev {
		return ErrConflict
	}
	return nil
}

func putStateTx(ctx context.Context, tx pgx.Tx, st State) error {
	_, err := tx.Exec(ctx, putState, st.WitnessID, st.LogID, st.CosignedSize, st.CosignedAt, st.LastAttemptAt, st.LastError, st.Refused, st.Refusal, st.Evidence)
	return err
}

// PutCosignature implements Store.
func (s PGStore) PutCosignature(ctx context.Context, term scheduler.Term, c Cosignature, st State, rev int64) error {
	return s.write(ctx, term, "cosignature", func(tx pgx.Tx) error {
		if err := lockRevision(ctx, tx, c.WitnessID, rev); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.ledger_cosignature (witness_id, log_id, size, cosigner_name, key_id, cosigned_at, sig)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (witness_id, log_id, size) DO UPDATE SET cosigner_name = EXCLUDED.cosigner_name, key_id = EXCLUDED.key_id,
				cosigned_at = EXCLUDED.cosigned_at, sig = EXCLUDED.sig, stored_at = now()
				WHERE EXCLUDED.cosigned_at > kingres_cp.ledger_cosignature.cosigned_at`,
			c.WitnessID, c.LogID, c.Size, c.Name, int64(c.KeyID), c.Time, c.Sig); err != nil {
			return err
		}
		return putStateTx(ctx, tx, st)
	})
}

// PutState implements Store.
func (s PGStore) PutState(ctx context.Context, term scheduler.Term, st State, rev int64) error {
	return s.write(ctx, term, "state", func(tx pgx.Tx) error {
		if err := lockRevision(ctx, tx, st.WitnessID, rev); err != nil {
			return err
		}
		return putStateTx(ctx, tx, st)
	})
}

// Cosignatures implements Store.
func (s PGStore) Cosignatures(ctx context.Context, logID, size int64) ([]Cosignature, error) {
	var out []Cosignature
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT witness_id, log_id, size, cosigner_name, key_id, cosigned_at, sig, stored_at
			FROM kingres_cp.ledger_cosignature WHERE log_id = $1 AND size = $2 ORDER BY cosigner_name`, logID, size)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c Cosignature
			var kid int64
			if err := rows.Scan(&c.WitnessID, &c.LogID, &c.Size, &c.Name, &kid, &c.Time, &c.Sig, &c.StoredAt); err != nil {
				return err
			}
			c.KeyID = uint32(kid) //nolint:gosec // the column is checked to 32 bits
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}
