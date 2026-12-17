// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcstore

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
)

// MirrorUpdate is a change of a mirror that is a draft, ready or paused (updateCdcMirror). A nil member is not changed.
type MirrorUpdate struct {
	NameCase       *string
	OnBlockedTable *string
	SnapshotMode   *string
	Options        json.RawMessage
}

// UpdateMirror changes the members that are given, while the state allows (409 mirror_active otherwise).
func (r Records) UpdateMirror(ctx context.Context, id int64, in MirrorUpdate) (Mirror, error) {
	var out Mirror
	pick := func(p *string, allowed ...string) (string, error) {
		if p == nil {
			return "", nil
		}
		return orDefault(*p, allowed[0], allowed...)
	}
	nc, err := pick(in.NameCase, "lower", "exact")
	if err != nil {
		return out, err
	}
	ob, err := pick(in.OnBlockedTable, "pause", "skip")
	if err != nil {
		return out, err
	}
	sm, err := pick(in.SnapshotMode, "auto", "initial", "incremental")
	if err != nil {
		return out, err
	}
	err = r.Run(ctx, func(tx pgx.Tx) error {
		m, err := lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := cdcmirror.Apply(cdcmirror.State(m.State), cdcmirror.ReqUpdate); err != nil {
			return err
		}
		out, err = scanMirror(tx.QueryRow(ctx, `UPDATE kingres_cp.cdc_mirror SET name_case = coalesce(nullif($2,''), name_case), on_blocked_table = coalesce(nullif($3,''), on_blocked_table),
			snapshot_mode = coalesce(nullif($4,''), snapshot_mode), options = coalesce($5::jsonb, options), updated_at = now() WHERE mirror_id = $1 RETURNING `+mirrorCols,
			id, nc, ob, sm, nullJSON(in.Options)))
		if err != nil {
			return err
		}
		return journal(ctx, tx, id, "mirror_updated", "", nil)
	})
	return out, err
}

// TableSummary counts the tables of a mirror per state.
type TableSummary struct {
	Total   int
	ByState map[string]int
}

// TableSummaries reads the summaries of every mirror in one query.
func (r Records) TableSummaries(ctx context.Context) (map[int64]TableSummary, error) {
	out := map[int64]TableSummary{}
	err := r.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT mirror_id, state, count(*) FROM kingres_cp.cdc_mirror_table GROUP BY mirror_id, state`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var st string
			var n int
			if err := rows.Scan(&id, &st, &n); err != nil {
				return err
			}
			s := out[id]
			if s.ByState == nil {
				s.ByState = map[string]int{}
			}
			s.ByState[st] = n
			s.Total += n
			out[id] = s
		}
		return rows.Err()
	})
	return out, err
}

// Cutover is the open (or newest) cutover record of a mirror.
type Cutover struct {
	MirrorID     int64
	Phase        string
	Plan         json.RawMessage
	PlanDigest   string
	PlannedBy    string
	PlannedAt    time.Time
	Options      json.RawMessage
	LevelTarget  json.RawMessage
	LevelReached json.RawMessage
	ProofAt      *time.Time
	Verification json.RawMessage
	ConfirmedBy  *string
	ConfirmedAt  *time.Time
	FinishedAt   *time.Time
	LastCode     *string
}

// GetCutover returns the newest cutover record of a mirror (404 not_found when there is none).
func (r Records) GetCutover(ctx context.Context, mirrorID int64) (Cutover, error) {
	var c Cutover
	err := r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := lock(ctx, tx, mirrorID); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT mirror_id, phase, plan, plan_digest, planned_by, planned_at, options, level_target, level_reached, proof_at, verification, confirmed_by, confirmed_at, finished_at, last_code
			FROM kingres_cp.cdc_cutover WHERE mirror_id = $1 ORDER BY cutover_id DESC LIMIT 1`, mirrorID).
			Scan(&c.MirrorID, &c.Phase, &c.Plan, &c.PlanDigest, &c.PlannedBy, &c.PlannedAt, &c.Options, &c.LevelTarget, &c.LevelReached, &c.ProofAt, &c.Verification, &c.ConfirmedBy, &c.ConfirmedAt, &c.FinishedAt, &c.LastCode)
		return notFound(err, "there is no cutover record for this mirror")
	})
	return c, err
}

// ConfirmDriver records the acknowledgement of a changed driver (section 12), for every server (server id "*").
func (r Records) ConfirmDriver(ctx context.Context, mirrorID int64, kind, digest, by string) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := lock(ctx, tx, mirrorID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cdc_driver_ack (mirror_id, server_id, kind, digest, ack_by) VALUES ($1, '*', $2, $3, $4) ON CONFLICT DO NOTHING`, mirrorID, kind, digest, by); err != nil {
			return err
		}
		return journal(ctx, tx, mirrorID, "driver_confirmed", "", map[string]string{"kind": kind, "by": by})
	})
}

// DriverRecord reads the digest of the driver the mirror was started with (cdc_mirror.driver_digest, section 12; empty: none recorded yet) and the digests of the kind that an
// administrator has acknowledged for the mirror (confirmCdcDriver).
func (r Records) DriverRecord(ctx context.Context, mirrorID int64, kind string) (digest string, acked map[string]bool, err error) {
	acked = map[string]bool{}
	err = r.Run(ctx, func(tx pgx.Tx) error {
		var d *string
		if err := tx.QueryRow(ctx, `SELECT driver_digest FROM kingres_cp.cdc_mirror WHERE mirror_id = $1`, mirrorID).Scan(&d); err != nil {
			return notFound(err, "there is no such mirror")
		}
		if d != nil {
			digest = *d
		}
		rows, err := tx.Query(ctx, `SELECT digest FROM kingres_cp.cdc_driver_ack WHERE mirror_id = $1 AND kind = $2`, mirrorID, kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a string
			if err := rows.Scan(&a); err != nil {
				return err
			}
			acked[a] = true
		}
		return rows.Err()
	})
	return digest, acked, err
}

// RecordDriver writes the digest of the driver a mirror is started with, when the digest recorded now is still expect (empty: none). It is a compare-and-set under the lock of the
// mirror, so two requests cannot both write, and the journal entry driver_changed (written when a recorded digest is replaced, one that confirmCdcDriver acknowledged) names the
// digest that was really replaced. It returns false when the record is no longer expect: the caller reads it again.
func (r Records) RecordDriver(ctx context.Context, mirrorID int64, kind, expect, digest string) (bool, error) {
	done := false
	err := r.Run(ctx, func(tx pgx.Tx) error {
		done = false
		if _, err := lock(ctx, tx, mirrorID); err != nil {
			return err
		}
		var old *string
		if err := tx.QueryRow(ctx, `SELECT driver_digest FROM kingres_cp.cdc_mirror WHERE mirror_id = $1`, mirrorID).Scan(&old); err != nil {
			return err
		}
		cur := ""
		if old != nil {
			cur = *old
		}
		if cur != expect {
			return nil
		}
		done = true
		if cur == digest {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET driver_digest = $2, updated_at = now() WHERE mirror_id = $1`, mirrorID, digest); err != nil {
			return err
		}
		if cur == "" {
			return nil
		}
		return journal(ctx, tx, mirrorID, "driver_changed", "", map[string]string{"kind": kind, "from": cur, "to": digest})
	})
	return done && err == nil, err
}

// LastSettingsChange reads who changed the truncate settings last and when (the journal entry settings_changed).
func (r Records) LastSettingsChange(ctx context.Context, mirrorID int64) (by string, at *time.Time, err error) {
	err = r.Run(ctx, func(tx pgx.Tx) error {
		var a time.Time
		var d json.RawMessage
		e := tx.QueryRow(ctx, `SELECT at, detail FROM kingres_cp.cdc_mirror_event WHERE mirror_id = $1 AND code = 'settings_changed' ORDER BY event_id DESC LIMIT 1`, mirrorID).Scan(&a, &d)
		if e == pgx.ErrNoRows {
			return nil
		}
		if e != nil {
			return e
		}
		at = &a
		var m map[string]string
		_ = json.Unmarshal(d, &m)
		by = m["by"]
		return nil
	})
	return by, at, err
}

// ObjectsLeft counts the objects a mirror made (or planned to make) that are not recorded as dropped: the abandon of a mirror refuses while there are some.
func (r Records) ObjectsLeft(ctx context.Context, mirrorID int64) (n int, err error) {
	err = r.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.cdc_mirror_object WHERE mirror_id = $1 AND state NOT IN ('dropped','left')`, mirrorID).Scan(&n)
	})
	return n, err
}
