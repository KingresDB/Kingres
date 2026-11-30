// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeraudit

import (
	"context"
	"fmt"
	"strings"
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
				audit_size, audit_root, audit_pos, audit_frontier, high_size, high_root, altered_detail, altered_at, audit_signed, ack_epoch
			FROM kingres_cp.ledger_audit_log WHERE $1 = '' OR database_name = $1 ORDER BY log_id`, db)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l LogState
			var g *int32
			if err := rows.Scan(&l.LogID, &l.Database, &l.Origin, &l.Kind, &g, &l.Cycle, &l.StageADone, &l.NextHeight, &l.Compared, &l.Done, &l.Finding, &l.Detail, &l.Document, &l.UnreadableCycles, &l.CheckedAt,
				&l.AuditSize, &l.AuditRoot, &l.AuditPos, &l.AuditFrontier, &l.HighSize, &l.HighRoot, &l.AlteredDetail, &l.AlteredAt, &l.AuditSigned, &l.AckEpoch); err != nil {
				return err
			}
			l.Group = g
			out = append(out, l)
		}
		return rows.Err()
	})
	return out, err
}

func nilIfEmpty(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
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

// SaveLog implements Store. It writes the progress and the result of a pass and never the finding, the mark or the epoch of an acknowledgement: those have
// their own statements (RaiseAltered, RaiseHigh, Acknowledge), so a pass that started before an acknowledgement cannot write it back.
func (s PGStore) SaveLog(ctx context.Context, term scheduler.Term, l LogState) error {
	return s.write(ctx, term, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.ledger_audit_log (log_id, database_name, origin, kind, shard_group, cycle, stage_a_done, next_height, compared, done, finding, detail, document, unreadable_cycles, checked_at,
			audit_size, audit_root, audit_pos, audit_frontier, audit_signed)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
			ON CONFLICT (log_id) DO UPDATE SET database_name = $2, origin = $3, kind = $4, shard_group = $5, cycle = $6, stage_a_done = $7, next_height = $8, compared = $9, done = $10,
				finding = $11, detail = $12, document = $13, unreadable_cycles = $14, checked_at = $15,
				audit_size = $16, audit_root = $17, audit_pos = $18, audit_frontier = $19, audit_signed = $20`,
			l.LogID, l.Database, l.Origin, l.Kind, l.Group, l.Cycle, l.StageADone, l.NextHeight, l.Compared, l.Done, l.Finding, l.Detail, nilIfEmpty(l.Document), l.UnreadableCycles, l.CheckedAt,
			l.AuditSize, nilIfEmpty(l.AuditRoot), l.AuditPos, nilIfEmpty(l.AuditFrontier), l.AuditSigned)
		return err
	})
}

// RaiseAltered implements Store: the finding is recorded only when no acknowledgement happened since the pass read the state (the epoch is the same) and
// none is recorded yet.
func (s PGStore) RaiseAltered(ctx context.Context, term scheduler.Term, logID, epoch int64, detail string, at time.Time) (bool, error) {
	done := false
	err := s.write(ctx, term, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.ledger_audit_log SET altered_detail = $3, altered_at = $4 WHERE log_id = $1 AND ack_epoch = $2 AND altered_detail = ''`, logID, epoch, detail, at)
		done = tag.RowsAffected() == 1
		return err
	})
	return done, err
}

// RaiseHigh implements Store: the mark is raised, never lowered, and only while the epoch is the one the pass read.
func (s PGStore) RaiseHigh(ctx context.Context, term scheduler.Term, logID, epoch, size int64, root []byte) (bool, error) {
	done := false
	err := s.write(ctx, term, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.ledger_audit_log SET high_size = $3, high_root = $4 WHERE log_id = $1 AND ack_epoch = $2 AND high_size <= $3`, logID, epoch, size, root)
		done = tag.RowsAffected() == 1
		return err
	})
	return done, err
}

// Acknowledge implements Store.
func (s PGStore) Acknowledge(ctx context.Context, term scheduler.Term, db string, group *int32, by, reason string, at time.Time) ([]AckRecord, error) {
	var out []AckRecord
	err := s.write(ctx, term, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT log_id, origin, shard_group, altered_detail, high_size, high_root FROM kingres_cp.ledger_audit_log
			WHERE database_name = $1 AND altered_detail <> '' AND ($2::int IS NULL OR shard_group = $2) ORDER BY log_id FOR UPDATE`, db, group)
		if err != nil {
			return err
		}
		for rows.Next() {
			a := AckRecord{Database: db, At: at, By: by, Reason: reason}
			if err := rows.Scan(&a.LogID, &a.Origin, &a.Group, &a.Finding, &a.OldHighSize, &a.OldHighRoot); err != nil {
				rows.Close()
				return err
			}
			out = append(out, a)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for i := range out {
			a := &out[i]
			if _, err := tx.Exec(ctx, `UPDATE kingres_cp.ledger_audit_log SET altered_detail = '', altered_at = NULL, high_size = 0, high_root = NULL, ack_epoch = ack_epoch + 1 WHERE log_id = $1`, a.LogID); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `INSERT INTO kingres_cp.ledger_audit_ack (database_name, log_id, origin, shard_group, acked_at, acked_by, reason, finding, old_high_size, old_high_root)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`, db, a.LogID, a.Origin, a.Group, at, by, reason, a.Finding, a.OldHighSize, nilIfEmpty(a.OldHighRoot)).Scan(&a.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && len(out) == 0 {
		err = ErrNotFound
	}
	return out, err
}

// Acks implements Store.
func (s PGStore) Acks(ctx context.Context, limit int) ([]AckRecord, error) {
	var out []AckRecord
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT id, database_name, log_id, origin, shard_group, acked_at, acked_by, reason, finding, old_high_size, old_high_root FROM kingres_cp.ledger_audit_ack ORDER BY id DESC LIMIT $1`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a AckRecord
			if err := rows.Scan(&a.ID, &a.Database, &a.LogID, &a.Origin, &a.Group, &a.At, &a.By, &a.Reason, &a.Finding, &a.OldHighSize, &a.OldHighRoot); err != nil {
				return err
			}
			a.At = a.At.UTC()
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}

// UnreportedAcks implements Store.
func (s PGStore) UnreportedAcks(ctx context.Context) ([]AckRecord, error) {
	var out []AckRecord
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT id, database_name, log_id, origin, shard_group, acked_at, acked_by, reason, finding, old_high_size, old_high_root FROM kingres_cp.ledger_audit_ack WHERE report_id IS NULL ORDER BY id LIMIT 500`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a AckRecord
			if err := rows.Scan(&a.ID, &a.Database, &a.LogID, &a.Origin, &a.Group, &a.At, &a.By, &a.Reason, &a.Finding, &a.OldHighSize, &a.OldHighRoot); err != nil {
				return err
			}
			a.At = a.At.UTC()
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}

// LinkAcks implements Store.
func (s PGStore) LinkAcks(ctx context.Context, term scheduler.Term, ids []int64, report int64) error {
	return s.write(ctx, term, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.ledger_audit_ack SET report_id = $2 WHERE id = ANY($1) AND report_id IS NULL`, ids, report)
		return err
	})
}

// Check implements Store: the tables must have the columns of the form of migration 0070 that this version reads. A development database that applied an
// earlier form of the migration lacks them; the error says so instead of every pass failing on a SQL error.
func (s PGStore) Check(ctx context.Context) error {
	var missing []string
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		for _, want := range [][2]string{{"ledger_audit_log", "audit_signed"}, {"ledger_audit_log", "ack_epoch"}, {"ledger_audit_log", "high_size"}, {"ledger_audit_ack", "report_id"}, {"ledger_check_report", "source"}} {
			var n int
			if err := c.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = 'kingres_cp' AND table_name = $1 AND column_name = $2`, want[0], want[1]).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				missing = append(missing, want[0]+"."+want[1])
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("the system database has an older form of the migration of the ledger audit (missing %s): it was made by a development build; recreate those tables (migration 0070 is a placeholder number that is assigned when the branch is merged)", strings.Join(missing, ", "))
	}
	return nil
}
