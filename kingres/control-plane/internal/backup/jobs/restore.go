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
	// Admin says that the person holds kingres_admin: a restore reads the old data of a table or a database from the backup, so any other person may restore only what the role
	// may read now (MayReadSource).
	Admin bool `json:"admin,omitempty"`
}

// sourceReader is what the check of the right to read the source needs of a session of the role (a pgx connection).
type sourceReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// MayReadSource is the rule (review M8 of phase 22) for who may restore a table or a database: a restore brings back data of the past, so the person who asks must be able to read the
// object now, or hold kingres_admin. For a table it is the SELECT privilege on the table in the live database (a table that was dropped since, or one the role cannot see, is for
// the administrator); for a database it is the ownership of the live database, directly or through a role that it is a member of (and the right to connect, which the session that
// runs this proves). The session is that of the role of the person who asked.
func MayReadSource(ctx context.Context, c sourceReader, req restoreplan.Request) error {
	switch req.Kind {
	case restoreplan.KindTable:
		sch, tab, _ := restoreplan.SplitName(req.Table)
		var ok, rls *bool
		err := c.QueryRow(ctx, `SELECT has_table_privilege(current_user, c.oid, 'SELECT'), c.relrowsecurity OR c.relforcerowsecurity FROM pg_class c WHERE c.oid = to_regclass($1)`, pgx.Identifier{sch, tab}.Sanitize()).Scan(&ok, &rls)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("checking the right to read %s.%s: %w", sch, tab, err)
		}
		if ok == nil || !*ok {
			return fail("forbidden", "the role of the person who asked cannot read the table %s.%s now (or the table is gone): a restore of a table needs the SELECT privilege on it, or the role kingres_admin", sch, tab)
		}
		if rls != nil && *rls {
			// the rows that the policies show the role now are not the rows of the backup: the old data of a table under row-level security is for the administrator
			return fail("forbidden", "the table %s.%s has row-level security: the role of the person who asked sees only some of its rows now, so a restore of it needs the role kingres_admin", sch, tab)
		}
	case restoreplan.KindDatabase:
		var ok *bool
		if err := c.QueryRow(ctx, `SELECT pg_has_role(current_user, datdba, 'USAGE') FROM pg_database WHERE datname = $1`, req.Database).Scan(&ok); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("checking the right to restore the database %s: %w", req.Database, err)
		}
		if ok == nil || !*ok {
			return fail("forbidden", "the role of the person who asked does not own the database %s: a restore of a database needs its ownership, or the role kingres_admin", req.Database)
		}
	}
	return nil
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
	if !in.Admin {
		// before the backup is read: what the role may not read now is not given back from the past
		pc, err := t.RoleConn(ctx, in.Plan.Request.Database, in.Role)
		if err != nil {
			return fail("forbidden", "%s", err.Error())
		}
		cerr := MayReadSource(ctx, pc, in.Plan.Request)
		_ = pc.Close(context.WithoutCancel(ctx))
		if cerr != nil {
			return cerr
		}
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
	_ = env.SetDetail(ctx, restoredDetail(rep, ref.Label, in.RestoreID))
	return nil
}

// restoredDetail is what the task says of a restore that completed; it names the number of objects that were left out because of who owns their code, and where the
// report lists them.
func restoredDetail(rep tablerestore.Report, backup string, restoreID int64) string {
	rows, leftOut := int64(0), 0
	for _, tr := range rep.Tables {
		rows += tr.Rows
		leftOut += len(tr.LeftOut)
	}
	d := fmt.Sprintf("restored %d table(s), %d rows, from %s", len(rep.Tables), rows, backup)
	if leftOut > 0 {
		d += fmt.Sprintf("; %d object(s) were NOT made again, the report of restore %d lists them with the reason and the statement that adds each (kingres-cli backup restore show %d)", leftOut, restoreID, restoreID)
	}
	return d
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
