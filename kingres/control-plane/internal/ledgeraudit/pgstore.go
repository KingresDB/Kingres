// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeraudit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerreport"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// PGStore is the Store in kingres_cp (migration 0070).
type PGStore struct{ Sys ledgerreport.SysFunc }

func (s PGStore) write(ctx context.Context, term scheduler.Term, f func(tx pgx.Tx) error) error {
	return s.Sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := term.Guard(ctx, tx); err != nil {
			return err
		}
		if err := f(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

// Setting implements Store.
func (s PGStore) Setting(ctx context.Context) (Setting, error) {
	var out Setting
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		var secs int
		if err := c.QueryRow(ctx, `SELECT enabled, interval_seconds, run_requested_at FROM kingres_cp.ledger_audit_setting`).Scan(&out.Enabled, &secs, &out.RunRequestedAt); err != nil {
			return err
		}
		out.Interval = time.Duration(secs) * time.Second
		if out.RunRequestedAt != nil {
			t := out.RunRequestedAt.UTC()
			out.RunRequestedAt = &t
		}
		return nil
	})
	return out, err
}

// UpdateSetting implements Store.
func (s PGStore) UpdateSetting(ctx context.Context, term scheduler.Term, enabled *bool, interval *time.Duration) (Setting, error) {
	err := s.write(ctx, term, func(tx pgx.Tx) error {
		var secs *int
		if interval != nil {
			v := int(interval.Seconds())
			secs = &v
		}
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.ledger_audit_setting SET enabled = coalesce($1, enabled), interval_seconds = coalesce($2, interval_seconds), updated_at = now()`, enabled, secs)
		return err
	})
	if err != nil {
		return Setting{}, err
	}
	return s.Setting(ctx)
}

// RequestRun implements Store.
func (s PGStore) RequestRun(ctx context.Context, term scheduler.Term, now time.Time) error {
	return s.write(ctx, term, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.ledger_audit_setting SET run_requested_at = $1, updated_at = now()`, now)
		return err
	})
}

// Cycles implements Store.
func (s PGStore) Cycles(ctx context.Context) ([]Cycle, error) {
	var out []Cycle
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT database_name, cycle, started_at, finished_at, source, last_result, coalesce(last_report, 0) FROM kingres_cp.ledger_audit_cycle ORDER BY database_name`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c Cycle
			if err := rows.Scan(&c.Database, &c.Cycle, &c.StartedAt, &c.FinishedAt, &c.Source, &c.LastResult, &c.LastReport); err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// StartCycle implements Store.
func (s PGStore) StartCycle(ctx context.Context, term scheduler.Term, db, source string, now time.Time) (Cycle, error) {
	var c Cycle
	err := s.write(ctx, term, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO kingres_cp.ledger_audit_cycle (database_name, cycle, started_at, finished_at, source) VALUES ($1, 1, $2, NULL, $3)
			ON CONFLICT (database_name) DO UPDATE SET cycle = kingres_cp.ledger_audit_cycle.cycle + 1, started_at = $2, finished_at = NULL, source = $3
			RETURNING database_name, cycle, started_at, finished_at, source, last_result, coalesce(last_report, 0)`, db, now, source).
			Scan(&c.Database, &c.Cycle, &c.StartedAt, &c.FinishedAt, &c.Source, &c.LastResult, &c.LastReport)
	})
	return c, err
}

// FinishCycle implements Store.
func (s PGStore) FinishCycle(ctx context.Context, term scheduler.Term, db string, cycle int64, now time.Time, result string, report int64) error {
	return s.write(ctx, term, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.ledger_audit_cycle SET finished_at = $3, last_result = $4, last_report = NULLIF($5, 0) WHERE database_name = $1 AND cycle = $2`,
			db, cycle, now, result, report)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrNotFound
		}
		return err
	})
}

// LogStates implements Store.
func (s PGStore) LogStates(ctx context.Context, db string) ([]LogState, error) {
	var out []LogState
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT log_id, database_name, origin, kind, shard_group, cycle, stage_a_done, next_height, compared, done, finding, detail, document, unreadable_cycles, checked_at,
				audit_size, audit_root, audit_pos, audit_frontier, high_size, high_root, altered_detail, altered_at
			FROM kingres_cp.ledger_audit_log WHERE $1 = '' OR database_name = $1 ORDER BY log_id`, db)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l LogState
			var g *int32
			if err := rows.Scan(&l.LogID, &l.Database, &l.Origin, &l.Kind, &g, &l.Cycle, &l.StageADone, &l.NextHeight, &l.Compared, &l.Done, &l.Finding, &l.Detail, &l.Document, &l.UnreadableCycles, &l.CheckedAt,
				&l.AuditSize, &l.AuditRoot, &l.AuditPos, &l.AuditFrontier, &l.HighSize, &l.HighRoot, &l.AlteredDetail, &l.AlteredAt); err != nil {
				return err
			}
			l.Group = g
			out = append(out, l)
		}
		return rows.Err()
	})
	return out, err
}

// SaveLog implements Store.
func (s PGStore) SaveLog(ctx context.Context, term scheduler.Term, l LogState) error {
	return s.write(ctx, term, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.ledger_audit_log (log_id, database_name, origin, kind, shard_group, cycle, stage_a_done, next_height, compared, done, finding, detail, document, unreadable_cycles, checked_at,
			audit_size, audit_root, audit_pos, audit_frontier, high_size, high_root, altered_detail, altered_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
			ON CONFLICT (log_id) DO UPDATE SET database_name = $2, origin = $3, kind = $4, shard_group = $5, cycle = $6, stage_a_done = $7, next_height = $8, compared = $9, done = $10,
				finding = $11, detail = $12, document = $13, unreadable_cycles = $14, checked_at = $15,
				audit_size = $16, audit_root = $17, audit_pos = $18, audit_frontier = $19, high_size = $20, high_root = $21, altered_detail = $22, altered_at = $23`,
			l.LogID, l.Database, l.Origin, l.Kind, l.Group, l.Cycle, l.StageADone, l.NextHeight, l.Compared, l.Done, l.Finding, l.Detail, nilIfEmpty(l.Document), l.UnreadableCycles, l.CheckedAt,
			l.AuditSize, nilIfEmpty(l.AuditRoot), l.AuditPos, nilIfEmpty(l.AuditFrontier), l.HighSize, nilIfEmpty(l.HighRoot), l.AlteredDetail, l.AlteredAt)
		return err
	})
}

func nilIfEmpty(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

// Acknowledge implements Store.
func (s PGStore) Acknowledge(ctx context.Context, term scheduler.Term, db string) (int, error) {
	n := 0
	err := s.write(ctx, term, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.ledger_audit_log SET altered_detail = '', altered_at = NULL, high_size = 0, high_root = NULL
			WHERE database_name = $1 AND altered_detail <> ''`, db)
		n = int(tag.RowsAffected())
		return err
	})
	if err == nil && n == 0 {
		err = ErrNotFound
	}
	return n, err
}

// DeleteLogs implements Store.
func (s PGStore) DeleteLogs(ctx context.Context, term scheduler.Term, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	return s.write(ctx, term, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.ledger_audit_log WHERE log_id = ANY($1)`, ids)
		return err
	})
}

// ClearRequest implements Store.
func (s PGStore) ClearRequest(ctx context.Context, term scheduler.Term, at time.Time) error {
	return s.write(ctx, term, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.ledger_audit_setting SET run_requested_at = NULL WHERE run_requested_at <= $1`, at)
		return err
	})
}
