// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// RestorePoint is a row of backup_restore_point (design 6.1 and 11.2): a cache of the catalogue object that lies in the repository.
type RestorePoint struct {
	ID           int64
	Name         string
	TakenAt      time.Time
	Trigger      string
	ScheduleID   *int64
	MapVersion   *int64
	Nodes        json.RawMessage
	Moves        json.RawMessage
	Prepared     json.RawMessage
	State        string // taken, failed or expired
	RepositoryID *int64
}

const restorePointCols = `id, name, taken_at, trigger, schedule_id, map_version, nodes, moves, prepared, state, repository_id`

func scanRestorePoint(r pgx.Row) (RestorePoint, error) {
	var p RestorePoint
	err := r.Scan(&p.ID, &p.Name, &p.TakenAt, &p.Trigger, &p.ScheduleID, &p.MapVersion, &p.Nodes, &p.Moves, &p.Prepared, &p.State, &p.RepositoryID)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// UpsertRestorePoint writes a restore point by its name (the name is unique): a second write of the same name replaces the state and the nodes, which is what a rebuild of
// the catalogue and the record of a point that failed after it was created both need.
func UpsertRestorePoint(ctx context.Context, db DB, p RestorePoint, actor string) (RestorePoint, error) {
	for _, f := range []*json.RawMessage{&p.Nodes, &p.Moves, &p.Prepared} {
		if len(*f) == 0 {
			*f = json.RawMessage(`null`)
		}
	}
	return scanRestorePoint(db.QueryRow(ctx, `INSERT INTO kingres_cp.backup_restore_point (name, taken_at, trigger, schedule_id, map_version, nodes, moves, prepared, state, repository_id, actor)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7::jsonb, $8::jsonb, $9, $10, $11)
		ON CONFLICT (name) DO UPDATE SET taken_at = EXCLUDED.taken_at, trigger = EXCLUDED.trigger, schedule_id = EXCLUDED.schedule_id, map_version = EXCLUDED.map_version,
			nodes = EXCLUDED.nodes, moves = EXCLUDED.moves, prepared = EXCLUDED.prepared, state = EXCLUDED.state, repository_id = EXCLUDED.repository_id, updated_at = now()
		RETURNING `+restorePointCols,
		p.Name, p.TakenAt, p.Trigger, p.ScheduleID, p.MapVersion, string(p.Nodes), string(p.Moves), string(p.Prepared), p.State, p.RepositoryID, actor))
}

// GetRestorePoint reads one restore point.
func GetRestorePoint(ctx context.Context, db DB, id int64) (RestorePoint, error) {
	return scanRestorePoint(db.QueryRow(ctx, `SELECT `+restorePointCols+` FROM kingres_cp.backup_restore_point WHERE id = $1`, id))
}

// ListRestorePoints reads the restore points, newest first.
func ListRestorePoints(ctx context.Context, db DB) ([]RestorePoint, error) {
	rows, err := db.Query(ctx, `SELECT `+restorePointCols+` FROM kingres_cp.backup_restore_point ORDER BY taken_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RestorePoint
	for rows.Next() {
		p, err := scanRestorePoint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// restorePointObject is the payload of a catalogue object of kind restorepoint (the JSON of restorepoint.Point).
type restorePointObject struct {
	Name       string          `json:"name"`
	TakenAt    time.Time       `json:"takenAt"`
	Trigger    string          `json:"trigger"`
	ScheduleID int64           `json:"scheduleId"`
	MapVersion int64           `json:"mapVersion"`
	Nodes      json.RawMessage `json:"nodes"`
	Moves      json.RawMessage `json:"moves"`
	Prepared   json.RawMessage `json:"prepared"`
	State      string          `json:"state"`
}

// rebuildRestorePoints fills backup_restore_point from the catalogue objects of kind restorepoint of the repository. A point that is in the rows, was taken into this
// repository and has no catalogue object any more is marked expired. It returns the number of points it read.
func rebuildRestorePoints(ctx context.Context, db DB, repositoryID int64, store repo.Store, actor string) (int, error) {
	objs, err := repo.ReadCatalog(ctx, store)
	if err != nil {
		return 0, err
	}
	have := map[string]bool{}
	n := 0
	for _, o := range objs {
		if o.Kind != "restorepoint" {
			continue
		}
		var p restorePointObject
		if err := json.Unmarshal(o.Payload, &p); err != nil || p.Name == "" {
			return n, fmt.Errorf("the catalogue object of the restore point %q cannot be read", o.Name)
		}
		row := RestorePoint{Name: p.Name, TakenAt: p.TakenAt, Trigger: p.Trigger, Nodes: p.Nodes, Moves: p.Moves, Prepared: p.Prepared, State: p.State, RepositoryID: &repositoryID}
		if row.Trigger == "" {
			row.Trigger = "unknown"
		}
		if row.State != "taken" && row.State != "failed" {
			row.State = "failed"
		}
		if p.MapVersion != 0 {
			row.MapVersion = &p.MapVersion
		}
		if p.ScheduleID != 0 {
			// the schedule may be gone on the cluster that reads this: the number is not kept
			row.ScheduleID = nil
		}
		if _, err := UpsertRestorePoint(ctx, db, row, actor); err != nil {
			return n, err
		}
		have[p.Name] = true
		n++
	}
	if _, err := db.Exec(ctx, `UPDATE kingres_cp.backup_restore_point SET state = 'expired', updated_at = now() WHERE repository_id = $1 AND state = 'taken' AND NOT (name = ANY($2))`, repositoryID, names(have)); err != nil {
		return n, err
	}
	return n, nil
}

func names(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
