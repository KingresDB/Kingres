// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// liveInOptions is the request of an incoming transfer as it is kept in live_transfer.options (no secret).
type liveInOptions struct {
	Tables            []livetransfer.InTableReport `json:"tables"` // the effective tables (kind and distribution after the choices)
	Acknowledge       []string                     `json:"acknowledge"`
	SourcePublication string                       `json:"sourcePublication,omitempty"`
	SourceDatabase    string                       `json:"sourceDatabase,omitempty"`
	Role              string                       `json:"role"`
	Locale            string                       `json:"locale"` // encoding|collate|ctype of the source
	Extensions        []ops.ImportExtension        `json:"extensions,omitempty"`
}

// liveInProgress is what is kept in live_transfer.progress besides the summaries: the structure that the steps make and the digests the stream is compared with.
type liveInProgress struct {
	Structure intransfer.Structure `json:"structure"`
	Digests   map[string]string    `json:"digests"`
	Columns   map[string][]string  `json:"columns"` // the columns of each table that the copy reads (a generated column is not carried)
	Major     int                  `json:"major"`
	C0        string               `json:"c0,omitempty"`
	// NotValid are the foreign keys that stayed NOT VALID at the cutover because the administrator acknowledged their violation.
	NotValid []string `json:"notValid,omitempty"`
	// Quiet is the level (the applied position) at which the quiet re-check before the finish passed; empty until it did (review M5).
	Quiet string `json:"quiet,omitempty"`
}

// liveInRecord is an incoming transfer as the steps and the runtime read it.
type liveInRecord struct {
	ID           int64
	Database     string
	ConnectionID int64
	State        string
	NameHex      string
	ClusterID    string
	CreatedBy    string
	Options      liveInOptions
	Report       livetransfer.Report
	Progress     liveInProgress
	Tables       []liveInTable
}

// liveInTable is a row of live_transfer_table of an incoming transfer.
type liveInTable struct {
	Schema, Name string
	Kind         string
	State        string
	CopyLSN      string
	RowsCopied   int64
	RowsApplied  int64
	LastCode     string
}

func (r liveInRecord) identity() livetransfer.Identity {
	return livetransfer.Identity{ID: r.ID, NameHex: r.NameHex, ClusterID: r.ClusterID}
}

// liveInStart is what the start writes.
type liveInStart struct {
	Database     string
	ConnectionID int64
	Options      liveInOptions
	Report       livetransfer.Report
	Progress     liveInProgress
	MaxActive    int
	By           livetransfer.Actor
}

// liveInRecords is the records side of an incoming transfer over the system database; List, Get, Move and Active are the shared ones.
type liveInRecords struct {
	liveOutRecords
}

// Insert writes the record in the state ready and its tables, in one transaction.
func (r liveInRecords) Insert(ctx context.Context, rec liveInStart) (int64, error) {
	hexName, err := nameHex()
	if err != nil {
		return 0, err
	}
	opts, _ := json.Marshal(rec.Options)
	pre, _ := json.Marshal(rec.Report)
	prog, _ := json.Marshal(rec.Progress)
	var id int64
	err = r.records.Run(ctx, func(tx pgx.Tx) error {
		if rec.MaxActive > 0 {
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
		if err := tx.QueryRow(ctx, `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, connection_id, name_hex, cluster_id, restore_epoch,
				options, preflight, progress, created_by, created_by_oid)
			VALUES ('in', $1, 'ready', $2, $3, $4, 0, $5::jsonb, $6::jsonb, $7::jsonb, $8, $9) RETURNING transfer_id`,
			rec.Database, rec.ConnectionID, hexName, cid, string(opts), string(pre), string(prog), rec.By.Name, rec.By.OID).Scan(&id); err != nil {
			return err
		}
		for _, t := range rec.Options.Tables {
			if t.State == "excluded" {
				continue
			}
			var dist []byte
			if t.Proposal != nil && t.Proposal.Distribution != nil {
				dist, _ = json.Marshal(t.Proposal.Distribution)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.live_transfer_table (transfer_id, schema_name, table_name, kind, distribution, state) VALUES ($1, $2, $3, $4, $5::jsonb, 'pending')`,
				id, t.Schema, t.Name, t.Kind, inNullJSON(dist)); err != nil {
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

func inNullJSON(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

// Load reads the record with its tables.
func (r liveInRecords) Load(ctx context.Context, id int64) (liveInRecord, error) {
	rec := liveInRecord{ID: id}
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		var conn *int64
		var opts, pre, prog []byte
		var dir string
		if err := tx.QueryRow(ctx, `SELECT direction, database_name, connection_id, state, name_hex, cluster_id, created_by, options, preflight, progress FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).
			Scan(&dir, &rec.Database, &conn, &rec.State, &rec.NameHex, &rec.ClusterID, &rec.CreatedBy, &opts, &pre, &prog); err != nil {
			return err
		}
		if dir != "in" {
			return livetransfer.ErrNotFound
		}
		if conn != nil {
			rec.ConnectionID = *conn
		}
		_ = json.Unmarshal(opts, &rec.Options)
		_ = json.Unmarshal(pre, &rec.Report)
		_ = json.Unmarshal(prog, &rec.Progress)
		rows, err := tx.Query(ctx, `SELECT schema_name, table_name, kind, state, coalesce(copy_lsn::text, ''), rows_copied, rows_applied, coalesce(last_code, '')
			FROM kingres_cp.live_transfer_table WHERE transfer_id = $1 ORDER BY schema_name, table_name`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t liveInTable
			if err := rows.Scan(&t.Schema, &t.Name, &t.Kind, &t.State, &t.CopyLSN, &t.RowsCopied, &t.RowsApplied, &t.LastCode); err != nil {
				return err
			}
			rec.Tables = append(rec.Tables, t)
		}
		return rows.Err()
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return rec, livetransfer.ErrNotFound
	}
	return rec, err
}

// SetC0 records the consistent point of the main slot.
func (r liveInRecords) SetC0(ctx context.Context, id int64, c0 string) error {
	return r.records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = coalesce(progress, '{}'::jsonb) || jsonb_build_object('c0', $2::text), updated_at = now() WHERE transfer_id = $1`, id, c0)
		return err
	})
}

// SetTable records the state of the copy of a table (copyLSN empty: not changed).
func (r liveInRecords) SetTable(ctx context.Context, id int64, schema, name, state, copyLSN string, rows int64, code string) error {
	return r.records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer_table SET state = $4, copy_lsn = coalesce(nullif($5, '')::pg_lsn, copy_lsn),
			rows_copied = CASE WHEN $6 >= 0 THEN $6 ELSE rows_copied END, last_code = nullif($7, '')
			WHERE transfer_id = $1 AND schema_name = $2 AND table_name = $3`, id, schema, name, state, copyLSN, rows, code)
		return err
	})
}

// AddApplied adds to the number of rows that the stream wrote into a table.
func (r liveInRecords) AddApplied(ctx context.Context, id int64, rows map[string]int64) error {
	return r.records.Run(ctx, func(tx pgx.Tx) error {
		for q, n := range rows {
			schema, name := splitQualifiedName(q)
			if _, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer_table SET rows_applied = rows_applied + $4 WHERE transfer_id = $1 AND schema_name = $2 AND table_name = $3`, id, schema, name, n); err != nil {
				return err
			}
		}
		return nil
	})
}

// InStates lists the incoming transfers in the given states (the runtime reads them).
func (r liveInRecords) InStates(ctx context.Context, states ...string) ([]int64, error) {
	var ids []int64
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT transfer_id FROM kingres_cp.live_transfer WHERE direction = 'in' AND state = ANY ($1) ORDER BY transfer_id`, states)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

// Direction reads the direction of a transfer.
func (r liveInRecords) Direction(ctx context.Context, id int64) (string, error) {
	var d string
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT direction FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&d)
	})
	return d, err
}

// IsSource says whether the connection exists and is of purpose source.
func (r liveInRecords) IsSource(ctx context.Context, id int64) (bool, error) {
	var purpose string
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT purpose FROM kingres_cp.transfer_connection WHERE connection_id = $1`, id).Scan(&purpose)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return purpose == "source", err
}

// SetDetail changes the detail of the state (a code) without moving the state.
func (r liveInRecords) SetDetail(ctx context.Context, id int64, detail string) error {
	return r.records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state_detail = nullif($2, ''), updated_at = now() WHERE transfer_id = $1`, id, detail)
		return err
	})
}

func splitQualifiedName(q string) (string, string) {
	for i := 0; i < len(q); i++ {
		if q[i] == '.' {
			return q[:i], q[i+1:]
		}
	}
	return "", q
}

// InRunning lists the incoming transfers whose goroutines must run: copying, streaming, and a cutover that has not reached the level (the stream goes on until then,
// and again after a failed verification or a cancel).
func (r liveInRecords) InRunning(ctx context.Context) ([]int64, error) {
	var ids []int64
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT transfer_id FROM kingres_cp.live_transfer WHERE direction = 'in'
			AND (state IN ('copying', 'streaming') OR (state = 'cutover' AND state_detail IS DISTINCT FROM 'level')) ORDER BY transfer_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

// EndedWithObjects lists the incoming transfers that are over and still have an object of the source or of the cluster that is not dropped: the janitor's work.
func (r liveInRecords) EndedWithObjects(ctx context.Context) (map[int64]string, error) {
	out := map[int64]string{}
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT t.transfer_id, t.state FROM kingres_cp.live_transfer t WHERE t.direction = 'in' AND t.state IN ('abandoned', 'failed', 'finished', 'expired')
			AND EXISTS (SELECT 1 FROM kingres_cp.live_transfer_object o WHERE o.transfer_id = t.transfer_id AND o.state <> 'dropped')`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var st string
			if err := rows.Scan(&id, &st); err != nil {
				return err
			}
			out[id] = st
		}
		return rows.Err()
	})
	return out, err
}

// PurgeEnded deletes the records of incoming transfers that ended more than days ago and have nothing left to remove (liveTransfer.retentionDays); it returns how many.
func (r liveInRecords) PurgeEnded(ctx context.Context, days int) (int64, error) {
	var n int64
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM kingres_cp.live_transfer t WHERE t.direction = 'in' AND t.state IN ('abandoned', 'failed', 'finished', 'expired')
			AND t.updated_at < now() - make_interval(days => $1)
			AND NOT EXISTS (SELECT 1 FROM kingres_cp.live_transfer_object o WHERE o.transfer_id = t.transfer_id AND o.state <> 'dropped')`, days)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// SetNotValid records the foreign keys that the cutover left NOT VALID (an empty list clears the record).
func (r liveInRecords) SetNotValid(ctx context.Context, id int64, names []string) error {
	if names == nil {
		names = []string{}
	}
	b, err := json.Marshal(names)
	if err != nil {
		return err
	}
	return r.records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = coalesce(progress, '{}'::jsonb) || jsonb_build_object('notValid', $2::text::jsonb), updated_at = now() WHERE transfer_id = $1`, id, string(b))
		return err
	})
}

// SetQuiet records that the source was quiet above the level.
func (r liveInRecords) SetQuiet(ctx context.Context, id int64, level string) error {
	return r.records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = coalesce(progress, '{}'::jsonb) || jsonb_build_object('quiet', $2::text), updated_at = now() WHERE transfer_id = $1`, id, level)
		return err
	})
}

// publicationNames are the publications that the stream of the transfer reads: the one that the source's administrator made and named, else the transfer's own, which
// carries the tables with a key, and the insert-only one of the tables without a key (each exists only when it has tables).
func (r liveInRecord) publicationNames() []string {
	if r.Options.SourcePublication != "" {
		return []string{r.Options.SourcePublication}
	}
	var keyed, keyless bool
	for _, t := range r.Options.Tables {
		if t.State == "excluded" {
			continue
		}
		if t.HasKey {
			keyed = true
		} else {
			keyless = true
		}
	}
	var out []string
	if keyed || !keyless {
		n, _ := livetransfer.SourcePublicationName(r.ID)
		out = append(out, n)
	}
	if keyless {
		n, _ := livetransfer.InsertOnlyPublicationName(r.ID)
		out = append(out, n)
	}
	return out
}
