// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/tablerestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The tasks of a restore (design 20). One restore of any kind runs at a time (the subject is the same for all of them).
const (
	KindRestoreTable    = "backup.restore.table"
	KindRestoreDatabase = "backup.restore.database"
	KindRestoreInstance = "backup.restore.instance"
	KindRestoreCluster  = "backup.restore.cluster"

	SubjectRestoreType = "cluster"
	SubjectRestoreID   = "backup-restore"
)

// Restorer restores one table or one database of a backup into the live cluster under a new name (internal/backup/tablerestore.Runner).
type Restorer interface {
	RestoreTable(ctx context.Context, lin engine.Lineage, ref engine.BackupRef, target engine.RecoveryTarget, db string, from, to tablerestore.Object, dst tablerestore.Target, dstDB string) (tablerestore.Report, error)
	RestoreDatabase(ctx context.Context, lin engine.Lineage, ref engine.BackupRef, target engine.RecoveryTarget, db, newDB string, dst tablerestore.Target) (tablerestore.Report, error)
}

// RoleConnector opens a session of a database role to a database of the live cluster: the restore loads with the right of the person who asked and with no more.
type RoleConnector func(ctx context.Context, database, role string) (*pgx.Conn, error)

type roleTarget struct {
	connect RoleConnector
	role    string
}

func (r roleTarget) Connect(ctx context.Context, database string) (*pgx.Conn, error) {
	return r.connect(ctx, database, r.role)
}

// RestoreInput is the input of backup.restore.table and backup.restore.database.
type RestoreInput struct {
	RestoreID    int64            `json:"restoreId"`
	RepositoryID int64            `json:"repositoryId"`
	Plan         restoreplan.Plan `json:"plan"`
	// Role is the database role of the person who asked: the load runs as it.
	Role string `json:"role"`
}

func (t *Tasks) restoreDefinitions() []task.Definition {
	step := []task.Step{{Name: "Restore the object from the backup into a scratch place and load it under the new name", Interruptible: true, Run: t.restoreObjectStep}}
	return []task.Definition{
		{Kind: KindRestoreTable, Steps: step, OnFail: t.restoreOnFail},
		{Kind: KindRestoreDatabase, Steps: step, OnFail: t.restoreOnFail},
	}
}

// recoveryTarget turns the target of the plan of a group into the target of the engine.
func recoveryTarget(g restoreplan.GroupTarget) (engine.RecoveryTarget, error) {
	switch g.Kind {
	case "name":
		return engine.RecoveryTarget{Kind: engine.TargetName, Value: g.Value}, nil
	case "time":
		return engine.RecoveryTarget{Kind: engine.TargetTime, Value: g.Value}, nil
	case "latest":
		return engine.RecoveryTarget{Kind: engine.TargetLatest}, nil
	}
	return engine.RecoveryTarget{}, fmt.Errorf("the plan has a target %q that a restore cannot end at", g.Kind)
}

func (t *Tasks) restoreObjectStep(ctx context.Context, env *task.Env) error {
	if err := checkHeld(ctx); err != nil {
		return err
	}
	var in RestoreInput
	if err := decode(env, &in); err != nil {
		return err
	}
	if t.Restorer == nil || t.RoleConn == nil {
		return fail("unsupported_operation", "this server cannot restore a table or a database")
	}
	if len(in.Plan.Groups) != 1 {
		return fail("bad_input", "the plan of a restore of a table or a database names one group")
	}
	g := in.Plan.Groups[0]
	if len(g.Backups) == 0 {
		return fail("bad_input", "the plan names no backup")
	}
	target, err := recoveryTarget(g.Target)
	if err != nil {
		return fail("bad_input", "%s", err.Error())
	}
	var spec RepoSpec
	err = t.Sys(ctx, func(c *pgx.Conn) error {
		row, err := catalog.GetRepository(ctx, c, in.RepositoryID)
		if err != nil {
			return err
		}
		if spec, err = SpecOf(row, t.ClusterID()); err != nil {
			return err
		}
		return catalog.StartRestoreRow(ctx, c, in.RestoreID)
	})
	if errors.Is(err, catalog.ErrNotFound) {
		return fail("not_found", "the repository %d does not exist", in.RepositoryID)
	}
	if err != nil {
		return err
	}
	lin := engine.Lineage{Repository: t.local(spec), GroupID: g.GroupID, SystemIdentifier: g.SystemIdentifier}
	ref := engine.BackupRef{Lineage: lin, Label: g.Backups[len(g.Backups)-1]}
	dst := roleTarget{connect: t.RoleConn, role: in.Role}
	var rep tablerestore.Report
	switch in.Plan.Kind {
	case restoreplan.KindTable:
		fs, ft, _ := restoreplan.SplitName(in.Plan.Request.Table)
		ts, tt, _ := restoreplan.SplitName(in.Plan.Request.NewName)
		rep, err = t.Restorer.RestoreTable(t.withLimits(ctx), lin, ref, target, in.Plan.Request.Database, tablerestore.Object{Schema: fs, Table: ft}, tablerestore.Object{Schema: ts, Table: tt}, dst, in.Plan.Request.Database)
	case restoreplan.KindDatabase:
		rep, err = t.Restorer.RestoreDatabase(t.withLimits(ctx), lin, ref, target, in.Plan.Request.Database, in.Plan.Request.NewName, dst)
	default:
		return fail("bad_input", "the kind %q is not a restore of a table or a database", in.Plan.Kind)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		code := "restore_failed"
		if errors.Is(err, tablerestore.ErrExists) {
			code = "new_name_exists"
		}
		if errors.Is(err, tablerestore.ErrDistributed) {
			code = "unsupported_operation"
		}
		return fail(code, "the restore failed and nothing that exists was changed: %s", err.Error())
	}
	result := map[string]any{"restoredAt": t.now().UTC(), "restorePoint": in.Plan.Point, "target": in.Plan.Target, "backup": ref.Label, "report": rep}
	if err := t.Sys(ctx, func(c *pgx.Conn) error { return catalog.FinishRestore(ctx, c, in.RestoreID, "completed", result) }); err != nil {
		return fmt.Errorf("recording the restore: %w", err)
	}
	rows := int64(0)
	for _, tr := range rep.Tables {
		rows += tr.Rows
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("restored %d table(s), %d rows, from %s", len(rep.Tables), rows, ref.Label))
	return nil
}

// restoreOnFail records the end of a restore that failed or was cancelled: the scratch place and the new object were removed by the step itself.
func (t *Tasks) restoreOnFail(ctx context.Context, tk task.Task) {
	var in RestoreInput
	if json.Unmarshal(tk.Input, &in) != nil || in.RestoreID == 0 {
		return
	}
	state := "failed"
	if tk.CancelRequested {
		state = "canceled"
	}
	reason := "the task ended"
	if tk.Error != nil {
		reason = tk.Error.Message
	}
	_ = t.Sys(ctx, func(c *pgx.Conn) error {
		r, err := catalog.GetRestore(ctx, c, in.RestoreID)
		if err != nil || r.State == "completed" {
			return nil
		}
		return catalog.FinishRestore(ctx, c, in.RestoreID, state, map[string]any{"error": reason})
	})
}
