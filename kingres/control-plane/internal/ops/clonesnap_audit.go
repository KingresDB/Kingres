// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// SystemAudit is one audit event that a task of phase 23 writes when it ends, because the request that started it could not know how long the database was closed or
// whether the work succeeded (design 22). The events of the requests (createDatabaseSnapshot, cloneDatabase, revertDatabaseToSnapshot) say what was asked and the task id;
// these say what came of it, under the same action name, with details.phase "finished". They hold names, ids and milliseconds, never a row of data.
type SystemAudit func(ctx context.Context, action, resourceType, resourceID, actor, outcome string, taskID int64, details map[string]any)

// auditEnd writes the closing audit event of a task; no sink (a test, or a server that has none) writes nothing.
func (o *Ops) auditEnd(ctx context.Context, action, resourceType, resourceID, actor string, taskID int64, ok bool, details map[string]any) {
	if o.AuditSystem == nil {
		return
	}
	if details == nil {
		details = map[string]any{}
	}
	if _, ok := details["phase"]; !ok {
		details["phase"] = "finished"
	}
	outcome := "success"
	if !ok {
		outcome = "failure"
	}
	o.AuditSystem(ctx, action, resourceType, resourceID, actor, outcome, taskID, details)
}

// closedMsOf reads the milliseconds a database was closed from the row of a snapshot (0 when none is recorded yet).
func (o *Ops) snapshotClosedMs(ctx context.Context, id int64) int64 {
	var ms *int32
	_ = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT closed_ms FROM kingres_cp.db_snapshot WHERE id = $1`, id).Scan(&ms)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if ms == nil {
		return 0
	}
	return int64(*ms)
}

func (o *Ops) cloneClosedMs(ctx context.Context, taskID int64) int64 {
	var ms *int32
	_ = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT closed_ms FROM kingres_cp.db_clone WHERE task_id = $1`, taskID).Scan(&ms)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if ms == nil {
		return 0
	}
	return int64(*ms)
}

func (o *Ops) auditSnapshotEnd(ctx context.Context, t task.Task, in snapshotInput, ok bool) {
	o.auditEnd(ctx, "createDatabaseSnapshot", "database", in.Database, in.Actor, t.ID, ok,
		map[string]any{"database": in.Database, "snapshot": in.Snapshot, "label": in.Label, "closedMs": o.snapshotClosedMs(ctx, in.Snapshot)})
}

func (o *Ops) auditCloneEnd(ctx context.Context, t task.Task, in cloneInput, ok bool) {
	d := map[string]any{"source": in.Source, "target": in.Database, "closedMs": o.cloneClosedMs(ctx, t.ID), "mode": in.Mode}
	action := "cloneDatabase"
	if in.Snapshot != 0 {
		action = "cloneDatabaseFromSnapshot"
		d["snapshot"] = in.Snapshot
	}
	o.auditEnd(ctx, action, "database", in.Database, in.Actor, t.ID, ok, d)
}

func (o *Ops) auditGoBackEnd(ctx context.Context, t task.Task, in goBackInput, ok bool) {
	o.auditEnd(ctx, "revertDatabaseToSnapshot", "database", in.Database, in.Actor, t.ID, ok,
		map[string]any{"database": in.Database, "snapshot": in.Snapshot, "kept": in.Before, "method": in.Method, "closedMs": o.snapshotClosedMs(ctx, in.Before)})
}
