// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The closure record (design sections 5.3 and 9, rule 2): one row of kingres_cp.db_closure for a database that a task has closed and one row of
// kingres_cp.db_closure_group for each group, holding the exact state to put back. It is written, with synchronous_commit on, before the first change to the database.

// closureGroupRec is the state of one group at the closure.
type closureGroupRec struct {
	Group       int32
	Instance    int
	OrigLimit   int
	OrigAllow   bool
	OrigComment *string
	State       string
}

// closureRecord is the row of a closed database and its groups.
type closureRecord struct {
	Database   string
	Task       int64
	Reason     string
	Nonce      string
	Stage      string
	ClosedAt   time.Time
	DeadlineAt time.Time
	FP         clonesnap.Fingerprint
	Groups     []closureGroupRec
}

func (r closureRecord) group(g int32) (closureGroupRec, bool) {
	for _, x := range r.Groups {
		if x.Group == g {
			return x, true
		}
	}
	return closureGroupRec{}, false
}

// readClosure reads the record of db; nil when the database has none.
func (o *Ops) readClosure(ctx context.Context, db string) (*closureRecord, error) {
	var rec *closureRecord
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var e error
		rec, e = readClosureTx(ctx, tx, db)
		return e
	})
	return rec, err
}

func readClosureTx(ctx context.Context, tx pgx.Tx, db string) (*closureRecord, error) {
	var r closureRecord
	var fp []byte
	err := tx.QueryRow(ctx, `SELECT database_name, task_id, reason, nonce, stage, closed_at, deadline_at, fingerprint FROM kingres_cp.db_closure WHERE database_name = $1`, db).
		Scan(&r.Database, &r.Task, &r.Reason, &r.Nonce, &r.Stage, &r.ClosedAt, &r.DeadlineAt, &fp)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(fp, &r.FP); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT group_id, instance_id, orig_connlimit, orig_allowconn, orig_comment, state FROM kingres_cp.db_closure_group WHERE database_name = $1 ORDER BY group_id`, db)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var g closureGroupRec
		if err := rows.Scan(&g.Group, &g.Instance, &g.OrigLimit, &g.OrigAllow, &g.OrigComment, &g.State); err != nil {
			return nil, err
		}
		r.Groups = append(r.Groups, g)
	}
	return &r, rows.Err()
}

// listClosures reads the names of the databases that have a closure record, with their tasks.
func (o *Ops) listClosures(ctx context.Context) ([]closureRecord, error) {
	var out []closureRecord
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT database_name FROM kingres_cp.db_closure ORDER BY database_name`)
		if err != nil {
			return err
		}
		var names []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			names = append(names, n)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, n := range names {
			r, err := readClosureTx(ctx, tx, n)
			if err != nil {
				return err
			}
			if r != nil {
				out = append(out, *r)
			}
		}
		return nil
	})
	return out, err
}

// writeClosure inserts the record with synchronous_commit on, in one transaction. It reports false (and writes nothing) when a record of the database exists.
func (o *Ops) writeClosure(ctx context.Context, r closureRecord) (bool, error) {
	fp, err := json.Marshal(r.FP.Normalize())
	if err != nil {
		return false, err
	}
	inserted := false
	err = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL synchronous_commit = on`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO kingres_cp.db_closure (database_name, task_id, reason, nonce, stage, deadline_at, fingerprint) VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (database_name) DO NOTHING`, r.Database, r.Task, r.Reason, r.Nonce, clonesnap.StageDoor, r.DeadlineAt, fp)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		for _, g := range r.Groups {
			if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.db_closure_group (database_name, group_id, instance_id, orig_connlimit, orig_allowconn, orig_comment, state) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				r.Database, g.Group, g.Instance, g.OrigLimit, g.OrigAllow, g.OrigComment, clonesnap.GroupOpen); err != nil {
				return err
			}
		}
		inserted = true
		return nil
	})
	return inserted, err
}

// setClosureStage records the stage of the closure.
func (o *Ops) setClosureStage(ctx context.Context, db, stage string) error {
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.db_closure SET stage = $2 WHERE database_name = $1`, db, stage)
		return err
	})
}

// setGroupState records what a group has reached.
func (o *Ops) setGroupState(ctx context.Context, db string, group int32, state string) error {
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.db_closure_group SET state = $3 WHERE database_name = $1 AND group_id = $2`, db, group, state)
		return err
	})
}

// deleteClosureGroup removes the row of a group that is open again; when it was the last one, the closure row goes with it.
func (o *Ops) deleteClosureGroup(ctx context.Context, db string, group int32) error {
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.db_closure_group WHERE database_name = $1 AND group_id = $2`, db, group); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.db_closure c WHERE c.database_name = $1 AND NOT EXISTS (SELECT 1 FROM kingres_cp.db_closure_group g WHERE g.database_name = c.database_name)`, db)
		return err
	})
}

// deleteClosure removes the record whole (a closure whose database has no group left to open).
func (o *Ops) deleteClosure(ctx context.Context, db string) error {
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.db_closure WHERE database_name = $1`, db)
		return err
	})
}
