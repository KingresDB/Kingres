// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// The cutover record (design section 6 and 14): one open row per mirror, written by the plan and completed by the cutover and the finish. The tasks of the cutover are the only
// writers; the REST read is GetCutover (extras.go).

// OpenCutover returns the open cutover record of a mirror (a row that is not superseded, finished, cancelled or failed); not_found when there is none.
func (r Records) OpenCutover(ctx context.Context, mirrorID int64) (Cutover, error) {
	var c Cutover
	err := r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := lock(ctx, tx, mirrorID); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT mirror_id, phase, plan, plan_digest, planned_by, planned_at, options, level_target, level_reached, proof_at, verification, confirmed_by, confirmed_at, finished_at, last_code
			FROM kingres_cp.cdc_cutover WHERE mirror_id = $1 AND phase NOT IN ('superseded','finished','cancelled','failed') ORDER BY cutover_id DESC LIMIT 1`, mirrorID).
			Scan(&c.MirrorID, &c.Phase, &c.Plan, &c.PlanDigest, &c.PlannedBy, &c.PlannedAt, &c.Options, &c.LevelTarget, &c.LevelReached, &c.ProofAt, &c.Verification, &c.ConfirmedBy, &c.ConfirmedAt, &c.FinishedAt, &c.LastCode)
		return notFound(err, "there is no open cutover record for this mirror")
	})
	return c, err
}

// PutPlan writes a new plan: an older row that was never confirmed (phase plan) becomes superseded, and the row of a cutover that is open (confirmed) is refused.
func (r Records) PutPlan(ctx context.Context, mirrorID int64, plan json.RawMessage, digest string, by Actor) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := lock(ctx, tx, mirrorID); err != nil {
			return err
		}
		var open string
		err := tx.QueryRow(ctx, `SELECT phase FROM kingres_cp.cdc_cutover WHERE mirror_id = $1 AND phase NOT IN ('superseded','finished','cancelled','failed') AND phase <> 'plan'`, mirrorID).Scan(&open)
		if err == nil {
			return refuse("cutover_open", "a cutover is open (phase "+open+"): cancel it before a new plan")
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_cutover SET phase = 'superseded' WHERE mirror_id = $1 AND phase = 'plan'`, mirrorID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cdc_cutover (mirror_id, phase, plan, plan_digest, planned_by, planned_by_oid) VALUES ($1, 'plan', $2::jsonb, $3, $4, $5)`,
			mirrorID, string(plan), digest, by.Name, by.OID); err != nil {
			return err
		}
		return journal(ctx, tx, mirrorID, "cutover_planned", "", map[string]string{"digest": digest, "by": by.Name})
	})
}

// CutoverUpdate names what a step of the cutover writes; a nil field is left as it is.
type CutoverUpdate struct {
	Phase        string
	Options      json.RawMessage
	LevelTarget  json.RawMessage
	LevelReached json.RawMessage
	ProofAt      *time.Time
	Verification json.RawMessage
	ConfirmedBy  string
	Confirmed    bool
	Finished     bool
	// LastCode is written as given; ClearCode clears it.
	LastCode  string
	ClearCode bool
}

// UpdateCutover writes the fields of u to the open cutover row of the mirror.
func (r Records) UpdateCutover(ctx context.Context, mirrorID int64, u CutoverUpdate) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := lock(ctx, tx, mirrorID); err != nil {
			return err
		}
		nj := func(b json.RawMessage) *string {
			if len(b) == 0 {
				return nil
			}
			s := string(b)
			return &s
		}
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_cutover SET
			phase = COALESCE(NULLIF($2,''), phase),
			options = COALESCE($3::jsonb, options),
			level_target = COALESCE($4::jsonb, level_target),
			level_reached = COALESCE($5::jsonb, level_reached),
			proof_at = COALESCE($6, proof_at),
			verification = COALESCE($7::jsonb, verification),
			confirmed_by = CASE WHEN $8 THEN $9 ELSE confirmed_by END,
			confirmed_at = CASE WHEN $8 THEN now() ELSE confirmed_at END,
			finished_at = CASE WHEN $10 THEN now() ELSE finished_at END,
			last_code = CASE WHEN $11 THEN NULL WHEN $12 <> '' THEN $12 ELSE last_code END
			WHERE cutover_id = (SELECT cutover_id FROM kingres_cp.cdc_cutover WHERE mirror_id = $1 AND phase NOT IN ('superseded','finished','cancelled','failed') ORDER BY cutover_id DESC LIMIT 1)`,
			mirrorID, u.Phase, nj(u.Options), nj(u.LevelTarget), nj(u.LevelReached), u.ProofAt, nj(u.Verification), u.Confirmed, u.ConfirmedBy, u.Finished, u.ClearCode, u.LastCode)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return refuse(CodeNotFound, "there is no open cutover record for this mirror")
		}
		return nil
	})
}

// CutoverEnds closes the open row with a final phase (finished, cancelled or failed).
func (r Records) CutoverEnds(ctx context.Context, mirrorID int64, phase, code string) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := lock(ctx, tx, mirrorID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_cutover SET phase = $2, last_code = COALESCE(NULLIF($3,''), last_code), finished_at = now()
			WHERE mirror_id = $1 AND phase NOT IN ('superseded','finished','cancelled','failed')`, mirrorID, phase, code)
		return err
	})
}

// SetTablesReleased marks every table that is not excluded as released: the guard is gone and the tables are the administrator's (the end of the finish).
func (r Records) SetTablesReleased(ctx context.Context, mirrorID int64) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := lock(ctx, tx, mirrorID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET state = 'released' WHERE mirror_id = $1 AND state NOT IN ('excluded','released')`, mirrorID)
		return err
	})
}

// Object is a row of the list of what a mirror made (side, kind, name, state).
type Object struct {
	Side, Kind, Name, State string
}

// ListObjects returns the objects of a kind that are not dropped, in the order they were written.
func (r Records) ListObjects(ctx context.Context, mirrorID int64, kind string) ([]Object, error) {
	var out []Object
	err := r.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT side, kind, name, state FROM kingres_cp.cdc_mirror_object WHERE mirror_id = $1 AND kind = $2 AND state <> 'dropped' ORDER BY object_id`, mirrorID, kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o Object
			if err := rows.Scan(&o.Side, &o.Kind, &o.Name, &o.State); err != nil {
				return err
			}
			out = append(out, o)
		}
		return rows.Err()
	})
	return out, err
}

// LeaveObjects marks what the mirror still holds as left in place (the end of the finish: the foreign keys and the identity columns stay with the tables, which are the
// administrator's now), so that the record of a finished mirror has no object to remove.
func (r Records) LeaveObjects(ctx context.Context, mirrorID int64) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		if _, err := lock(ctx, tx, mirrorID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_object SET state = 'left', updated_at = now() WHERE mirror_id = $1 AND state NOT IN ('dropped','left')`, mirrorID)
		return err
	})
}
