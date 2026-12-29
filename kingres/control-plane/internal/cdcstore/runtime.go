// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcstore

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
)

// systemEdges are the changes of state that the system makes (the tasks and the keeper), as opposed to the requests of an administrator (cdcmirror.Apply). Each is from a
// state to the states it may go to; the cutover's own states are moved by the cutover tasks.
var systemEdges = map[cdcmirror.State][]cdcmirror.State{
	cdcmirror.Preflight:    {cdcmirror.Ready, cdcmirror.Draft, cdcmirror.Failed},
	cdcmirror.Preparing:    {cdcmirror.Snapshotting, cdcmirror.Failed},
	cdcmirror.Snapshotting: {cdcmirror.Streaming, cdcmirror.Degraded, cdcmirror.Paused, cdcmirror.Broken},
	cdcmirror.Streaming:    {cdcmirror.Snapshotting, cdcmirror.Degraded, cdcmirror.Paused, cdcmirror.Broken, cdcmirror.Cutover},
	cdcmirror.Cutover:      {cdcmirror.Streaming, cdcmirror.Finishing, cdcmirror.Broken},
	cdcmirror.Finishing:    {cdcmirror.Finished, cdcmirror.Broken},
	cdcmirror.Degraded:     {cdcmirror.Streaming, cdcmirror.Snapshotting, cdcmirror.Paused, cdcmirror.Broken},
	cdcmirror.Paused:       {cdcmirror.Broken},
	cdcmirror.Stopping:     {cdcmirror.Stopped, cdcmirror.Paused},
}

// SystemTransition moves a mirror to a state by an edge of the system (a task or the keeper), journals it with the code, and returns the record. A mirror already in the
// state is left as it is (the keeper repeats). Any other edge is refused as invalid_state.
func (r Records) SystemTransition(ctx context.Context, id int64, to cdcmirror.State, code, detail string) (Mirror, error) {
	var out Mirror
	err := r.Run(ctx, func(tx pgx.Tx) error {
		m, err := lock(ctx, tx, id)
		if err != nil {
			return err
		}
		out = m
		from := cdcmirror.State(m.State)
		if from == to {
			return nil
		}
		ok := false
		for _, s := range systemEdges[from] {
			ok = ok || s == to
		}
		if !ok {
			return refuse(cdcmirror.CodeInvalidState, fmt.Sprintf("the system cannot move a mirror from %s to %s", from, to))
		}
		out, err = scanMirror(tx.QueryRow(ctx, `UPDATE kingres_cp.cdc_mirror SET state = $2, state_detail = nullif($3,''), updated_at = now(),
			started_at = CASE WHEN started_at IS NULL AND $2 IN ('snapshotting','streaming') THEN now() ELSE started_at END,
			stopped_at = CASE WHEN $2 = 'stopped' THEN now() ELSE stopped_at END WHERE mirror_id = $1 RETURNING `+mirrorCols, id, string(to), detail))
		if err != nil {
			return err
		}
		return journal(ctx, tx, id, code, "", map[string]string{"from": m.State, "to": string(to), "detail": detail})
	})
	return out, err
}

// BlockTable makes a table blocked with a code at the position (a JSON text of the position) where the transaction was refused. A table already blocked keeps its first code.
func (r Records) BlockTable(ctx context.Context, id int64, schema, table, code string, at []byte) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		t, err := tableForUpdate(ctx, tx, id, schema, table)
		if err != nil {
			return err
		}
		if t.State == "blocked" {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET state = 'blocked', blocked_code = $4, blocked_at = $5::jsonb WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3`,
			id, schema, table, code, string(at)); err != nil {
			return err
		}
		return journal(ctx, tx, id, "table_blocked", schema+"."+table, map[string]string{"code": code})
	})
}

// AddSkipped counts events of a blocked table that were not applied (onBlockedTable = skip); such a table is never resumed without a new snapshot.
func (r Records) AddSkipped(ctx context.Context, id int64, schema, table string, n int) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET skipped_events = skipped_events + $4 WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3`, id, schema, table, n)
		return err
	})
}

// ConsumeTruncateApproval uses up the one-shot approval of a blocked truncate, and the table goes back to mirrored.
func (r Records) ConsumeTruncateApproval(ctx context.Context, id int64, schema, table string) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET truncate_approved = NULL, state = CASE WHEN state = 'blocked' THEN 'mirrored' ELSE state END,
			blocked_code = NULL, blocked_at = NULL WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3`, id, schema, table); err != nil {
			return err
		}
		return journal(ctx, tx, id, "truncate_applied", schema+"."+table, nil)
	})
}

// MarkTableMirrored records the position at which a table became mirrored (strict mode applies above it) and clears the cursor.
func (r Records) MarkTableMirrored(ctx context.Context, id int64, schema, table string, at []byte) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET state = 'mirrored', mirrored_at = $4::jsonb, snapshot_cursor = NULL, last_code = NULL
			WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3 AND state IN ('snapshotting','pending')`, id, schema, table, string(at)); err != nil {
			return err
		}
		return journal(ctx, tx, id, "table_mirrored", schema+"."+table, nil)
	})
}

// BeginTableSnapshot sets a table snapshotting with the method (cdc.snapshot.table step 3).
func (r Records) BeginTableSnapshot(ctx context.Context, id int64, schema, table, method string) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET state = 'snapshotting', snapshot_method = $4, blocked_code = NULL, blocked_at = NULL, skipped_events = 0,
			mirrored_at = NULL, rows_copied = 0, snapshot_cursor = NULL, structure_digest = '', columns = '[]'::jsonb WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3 AND state NOT IN ('excluded','released')`, id, schema, table, method); err != nil {
			return err
		}
		return journal(ctx, tx, id, "table_snapshotting", schema+"."+table, map[string]string{"method": method})
	})
}

// AddRows adds to the counters of a table (rows copied by the snapshot, rows applied by the stream).
func (r Records) AddRows(ctx context.Context, id int64, schema, table string, copied, applied int64) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET rows_copied = rows_copied + $4, rows_applied = rows_applied + $5 WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3`,
			id, schema, table, copied, applied)
		return err
	})
}

// TableApprovals returns, for each table of the mirror that has a one-shot approval of a truncate, the position text it was recorded at.
func (r Records) TableApprovals(ctx context.Context, id int64) (map[string]string, error) {
	out := map[string]string{}
	err := r.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT source_schema || '.' || source_table, truncate_approved::text FROM kingres_cp.cdc_mirror_table WHERE mirror_id = $1 AND truncate_approved IS NOT NULL`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n, p string
			if err := rows.Scan(&n, &p); err != nil {
				return err
			}
			out[n] = p
		}
		return rows.Err()
	})
	return out, err
}

// PutObject records an object of a mirror before it is made (state planned) and after (created, dropped or left); the same object is updated, never recorded twice.
func (r Records) PutObject(ctx context.Context, id int64, side, kind, name, state string) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `WITH u AS (UPDATE kingres_cp.cdc_mirror_object SET state = $5, updated_at = now() WHERE mirror_id = $1 AND side = $2 AND kind = $3 AND name = $4 RETURNING 1)
			INSERT INTO kingres_cp.cdc_mirror_object (mirror_id, side, kind, name, state) SELECT $1, $2, $3, $4, $5 WHERE NOT EXISTS (SELECT 1 FROM u)`, id, side, kind, name, state)
		return err
	})
}

// PutPreflight stores the report of a preflight in the mirror record and journals it (the report is the detail of the event).
func (r Records) PutPreflight(ctx context.Context, id int64, report json.RawMessage) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := lock(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET preflight = $2::jsonb, updated_at = now() WHERE mirror_id = $1`, id, string(report)); err != nil {
			return err
		}
		return journal(ctx, tx, id, "preflight_done", "", json.RawMessage(report))
	})
}

// RecordProgress writes the commit_seq of the progress row of the target and its position as the last that the keeper saw (design section 22: a target restored from an older
// backup shows a progress row behind this record). The record only moves forward: a call with an older seq changes nothing.
func (r Records) RecordProgress(ctx context.Context, id int64, seq int64, position json.RawMessage) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET record_seq = $2, record_position = $3::jsonb WHERE mirror_id = $1 AND record_seq < $2`, id, seq, string(position))
		return err
	})
}

// PutAcknowledgements sets the list of acknowledgements in the options of the mirror (the start's acknowledgements: the runner of a kind that writes to its source needs them at
// every start of the stream).
func (r Records) PutAcknowledgements(ctx context.Context, id int64, acks []string) error {
	b, err := json.Marshal(acks)
	if err != nil {
		return err
	}
	return r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := lock(ctx, tx, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET options = jsonb_set(coalesce(options, '{}'::jsonb), '{acknowledge}', $2::jsonb), updated_at = now() WHERE mirror_id = $1`, id, string(b))
		return err
	})
}

// RecordStructure compares the structure that the stream announced for a table with the one recorded for it (rule C8). The first structure that a table is seen with is
// recorded (columns and digest) and is not a change; a table that was put back to snapshotting (BeginTableSnapshot) has no record and adopts the new one. changed is true
// when a record exists and its digest differs; the record is then left as it is, and old is its digest.
func (r Records) RecordStructure(ctx context.Context, id int64, schema, table, digest string, columns json.RawMessage) (changed bool, old string, err error) {
	err = r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := tableForUpdate(ctx, tx, id, schema, table); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT structure_digest FROM kingres_cp.cdc_mirror_table WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3`, id, schema, table).Scan(&old); err != nil {
			return err
		}
		switch old {
		case digest:
			return nil
		case "":
			_, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET structure_digest = $4, columns = $5::jsonb WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3`,
				id, schema, table, digest, string(columns))
			return err
		}
		changed = true
		return nil
	})
	return changed, old, err
}

// SetSummary writes the summary that the mirror's page and the keeper read: the lag in seconds (nil: not measured) and the position as text.
func (r Records) SetSummary(ctx context.Context, id int64, lagSeconds *float64, position string) error {
	doc, err := json.Marshal(map[string]any{"lagSeconds": lagSeconds, "position": position})
	if err != nil {
		return err
	}
	return r.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET progress = $2 WHERE mirror_id = $1`, id, doc)
		return err
	})
}

// ResetRowsCopied sets the rows-copied counter of a table to zero: a snapshot that starts again from the first row (a kind that the runner process reads, started with no token)
// must not add its rows to those of the attempts before it (ADR 0086, trial K-T3: 3 rows showed as 21).
func (r Records) ResetRowsCopied(ctx context.Context, id int64, schema, table string) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET rows_copied = 0 WHERE mirror_id = $1 AND source_schema = $2 AND source_table = $3 AND state = 'snapshotting'`, id, schema, table)
		return err
	})
}
