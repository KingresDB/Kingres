// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// liveOutRecords is liveOutStore over the system database (migration 0059).
type liveOutRecords struct {
	records livetransfer.Records
	now     func() time.Time
}

var _ liveOutStore = liveOutRecords{}

const summaryColumns = `transfer_id, direction, mode, database_name, connection_id, state, state_detail, created_by, created_at, updated_at, expires_at,
	(progress #>> '{sequences,at}')::timestamptz, progress #>> '{sequences,result}'`

func scanSummary(row pgx.Row) (livetransfer.Summary, error) {
	var s livetransfer.Summary
	var mode *string
	err := row.Scan(&s.ID, &s.Direction, &mode, &s.Database, &s.Connection, &s.State, &s.Detail, &s.CreatedBy, &s.CreatedAt, &s.UpdatedAt, &s.ExpiresAt, &s.SequencesSetAt, &s.SequencesResult)
	if mode != nil {
		s.Mode = *mode
	}
	return s, err
}

// List implements liveOutStore.
func (r liveOutRecords) List(ctx context.Context) ([]livetransfer.Summary, error) {
	var out []livetransfer.Summary
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+summaryColumns+` FROM kingres_cp.live_transfer ORDER BY transfer_id DESC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			s, err := scanSummary(rows)
			if err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}

// Get implements liveOutStore.
func (r liveOutRecords) Get(ctx context.Context, id int64) (livetransfer.Summary, error) {
	var s livetransfer.Summary
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		var err error
		s, err = scanSummary(tx.QueryRow(ctx, `SELECT `+summaryColumns+` FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return s, livetransfer.ErrNotFound
	}
	return s, err
}

// IsTarget implements liveOutStore.
func (r liveOutRecords) IsTarget(ctx context.Context, id int64) (bool, error) {
	var purpose string
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT purpose FROM kingres_cp.transfer_connection WHERE connection_id = $1`, id).Scan(&purpose)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return purpose == "target", err
}

// Active implements liveOutStore.
func (r liveOutRecords) Active(ctx context.Context) (int, error) { return r.records.ActiveCount(ctx) }

// Move implements liveOutStore.
func (r liveOutRecords) Move(ctx context.Context, id int64, from, to, detail string) (bool, error) {
	var moved bool
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state = $3, state_detail = nullif($4, ''), updated_at = now() WHERE transfer_id = $1 AND state = $2`, id, from, to, detail)
		moved = err == nil && tag.RowsAffected() == 1
		return err
	})
	return moved, err
}

func nameHex() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// tableKindColumn maps the kind of a table of the plan to the column of live_transfer_table.
func tableKindColumn(k livetransfer.TableKind) string {
	switch k {
	case livetransfer.KindHash:
		return "distributed"
	case livetransfer.KindReference:
		return "reference"
	}
	return "local"
}

// Insert implements liveOutStore.
func (r liveOutRecords) Insert(ctx context.Context, rec liveStartRecord) (int64, error) {
	hexName, err := nameHex()
	if err != nil {
		return 0, err
	}
	opts, _ := json.Marshal(map[string]any{"adoptTables": rec.AdoptTables, "acknowledge": rec.Acknowledge, "targetAddresses": rec.TargetAddresses})
	pre, _ := json.Marshal(rec.Report)
	prog, _ := json.Marshal(map[string]any{"plan": rec.Pin, "baseline": rec.Baseline})
	days := rec.MaxOutDays
	if days < 1 {
		days = 1
	}
	expires := r.now().Add(time.Duration(days) * 24 * time.Hour)
	adopt := map[string]bool{}
	for _, a := range rec.AdoptTables {
		adopt[a] = true
	}
	var id int64
	err = r.records.Run(ctx, func(tx pgx.Tx) error {
		if rec.MaxActive > 0 {
			// One lock for the starts of the cluster, held to the end of this transaction: the count and the insert are one step.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('kingres.live_transfer.start'))`); err != nil {
				return err
			}
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.live_transfer WHERE state <> ALL ($1)`, livetransfer.EndStates).Scan(&n); err != nil {
				return err
			}
			if n >= rec.MaxActive {
				return &maxActiveError{Active: n}
			}
		}
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = 'cluster.id'`).Scan(&raw); err != nil {
			return err
		}
		var cid string
		if err := json.Unmarshal(raw, &cid); err != nil || cid == "" {
			return errors.New("the id of the cluster cannot be read")
		}
		if err := tx.QueryRow(ctx, `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, mode, connection_id, name_hex, cluster_id, restore_epoch, expires_at,
				options, preflight, progress, created_by, created_by_oid)
			VALUES ('out', $1, 'ready', 'push', $2, $3, $4, 0, $5, $6::jsonb, $7::jsonb, $8::jsonb, $9, $10) RETURNING transfer_id`,
			rec.Database, rec.ConnectionID, hexName, cid, expires, string(opts), string(pre), string(prog), rec.By.Name, rec.By.OID).Scan(&id); err != nil {
			return err
		}
		for _, t := range rec.Tables {
			if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.live_transfer_table (transfer_id, schema_name, table_name, kind, state, adopted) VALUES ($1, $2, $3, $4, 'pending', $5)`,
				id, t.Schema, t.Name, tableKindColumn(t.Kind), adopt[t.Schema+"."+t.Name]); err != nil {
				return err
			}
		}
		return nil
	})
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return 0, livetransfer.ErrActive
	}
	return id, err
}

// Recheck implements liveOutStore.
func (r liveOutRecords) Recheck(ctx context.Context, id int64) (liveRecheck, error) {
	var rc liveRecheck
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		var conn *int64
		var opts, pre, plan, base []byte
		if err := tx.QueryRow(ctx, `SELECT database_name, connection_id, state, options, preflight, progress -> 'plan', progress -> 'baseline' FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).
			Scan(&rc.Database, &conn, &rc.State, &opts, &pre, &plan, &base); err != nil {
			return err
		}
		if conn != nil {
			rc.ConnectionID = *conn
		}
		var o struct {
			AdoptTables     []string `json:"adoptTables"`
			Acknowledge     []string `json:"acknowledge"`
			TargetAddresses []string `json:"targetAddresses"`
		}
		_ = json.Unmarshal(opts, &o)
		rc.AdoptTables, rc.Acknowledge, rc.TargetAddresses = o.AdoptTables, o.Acknowledge, o.TargetAddresses
		var p struct {
			Digest string `json:"digest"`
		}
		_ = json.Unmarshal(pre, &p)
		rc.Digest = p.Digest
		if len(plan) > 0 && string(plan) != "null" {
			rc.Pin = new(livePin)
			if err := json.Unmarshal(plan, rc.Pin); err != nil {
				return fmt.Errorf("the pinned plan of the transfer cannot be read")
			}
		}
		if len(base) > 0 && string(base) != "null" {
			rc.Baseline = new(liveBaseline)
			if err := json.Unmarshal(base, rc.Baseline); err != nil {
				return fmt.Errorf("the baseline of the transfer cannot be read")
			}
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return rc, livetransfer.ErrNotFound
	}
	return rc, err
}
