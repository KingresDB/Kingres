// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// cloneSnapshotLock serialises two changes of the document: a change reads the document, lays the update over it and writes it back, so two at once would lose one.
const cloneSnapshotLock = "kingres_cp.cloneSnapshot.settings"

// CloneSnapshotSettings is getCloneSnapshotSettings: the document of the system database over the defaults (phase 23, section 6).
func (o *Ops) CloneSnapshotSettings(ctx context.Context) (clonesnap.Settings, error) {
	var s clonesnap.Settings
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var e error
		s, e = clonesnap.Load(ctx, tx)
		return e
	})
	return s, wrap(err)
}

// UpdateCloneSnapshotSettings is updateCloneSnapshotSettings: it lays the update over the stored document, checks the whole result against the ranges (every refused field is reported
// at once, nothing is stored when one is refused) and stores it, in one transaction under a lock of its own. It returns the settings before and after, for the audit event.
func (o *Ops) UpdateCloneSnapshotSettings(ctx context.Context, u clonesnap.Update) (before, after clonesnap.Settings, err error) {
	err = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, cloneSnapshotLock); e != nil {
			return e
		}
		cur, e := clonesnap.Load(ctx, tx)
		if e != nil {
			return e
		}
		next := cur.Apply(u)
		if bad := next.Validate(); len(bad) > 0 {
			fe := make([]problem.FieldError, 0, len(bad))
			for _, b := range bad {
				fe = append(fe, field(b.Path, b.Message, b.Code))
			}
			return problem.Validation("The settings are invalid.", fe...)
		}
		if e := clonesnap.Save(ctx, tx, next); e != nil {
			return e
		}
		before, after = cur, next
		return nil
	})
	return before, after, wrap(err)
}
