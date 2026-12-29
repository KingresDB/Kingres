// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// tableNotEmpty marks the refusal of the statement that drops a table only while it holds no row.
const tableNotEmpty = "kingres_mirror_table_not_empty"

// clearTargetTables closes the records of the target tables of a mirror that is being removed, and of their triggers, after looking at what is there. A start that failed
// in the middle (a later table refused, a statement of the preparation that failed) leaves the tables it had made, guarded by the mirror, and nothing else can stop or
// release them, so the mirror could not be removed ("The mirror still has 1 recorded objects"); the same held for the records of a stopped mirror. A table that does not
// exist is recorded as dropped; one that the mirror no longer guards (released, kept by a stop) is the administrator's and is recorded as left; one that the mirror
// still guards and that holds no row is dropped; one that holds rows is kept, and the removal is refused until it is released.
func (d *Driver) clearTargetTables(ctx context.Context, mirrorID int64) error {
	if d.Cut == nil || d.Run == nil {
		return nil
	}
	var left []cdcstore.Object
	for _, k := range []string{"table", "trigger"} {
		objs, err := d.Cut.ListObjects(ctx, mirrorID, k)
		if err != nil {
			return err
		}
		for _, o := range objs {
			if o.Side == "target" && o.State != "dropped" && o.State != "left" {
				left = append(left, o)
			}
		}
	}
	if len(left) == 0 {
		// a start that failed at its first table made the roles of the mirror and no table
		if m, err := d.Records.GetMirror(ctx, mirrorID); err == nil && m.State == "failed" && d.Nodes != nil {
			d.dropMirrorRoles(ctx, m)
		}
		return nil
	}
	m, err := d.Records.GetMirror(ctx, mirrorID)
	if err != nil {
		return err
	}
	if cdccutover.State(m.State).Active() {
		return problem.New(problem.MirrorActive, "The mirror "+m.Name+" is "+m.State+"; stop it first.")
	}
	if d.Nodes == nil {
		return errors.New("the target tables cannot be looked at: no session on the target is available")
	}
	recs, err := d.Run.ListTables(ctx, mirrorID)
	if err != nil {
		return err
	}
	names := map[string][2]string{}
	for _, r := range recs {
		names[r.TargetSchema+"."+r.TargetTable] = [2]string{r.TargetSchema, r.TargetTable}
	}
	fate := map[string]string{} // "dropped", "left" or "" (kept)
	var held []string
	noDatabase := false
	for _, o := range left {
		if _, done := fate[o.Name]; done {
			continue
		}
		t, ok := names[o.Name]
		if !ok {
			schema, name, err := splitTable(o.Name)
			if err != nil {
				return err
			}
			t = [2]string{schema, name}
		}
		owner, err := d.Nodes.TableOwner(ctx, m.Database, t[0], t[1])
		switch {
		case err != nil && noSuchDatabase(err):
			fate[o.Name], noDatabase = "dropped", true
		case err != nil:
			return fmt.Errorf("the table %s: %w", o.Name, err)
		case owner == "":
			fate[o.Name] = "dropped"
		case owner != cdcguard.OwnerRole(m.ID):
			fate[o.Name] = "left"
		default:
			q, err := sqlx.QualifiedIdent(t[0], t[1])
			if err != nil {
				return err
			}
			err = d.Nodes.Router(ctx, m.Database, []string{"BEGIN", "LOCK TABLE " + q.String() + " IN ACCESS EXCLUSIVE MODE",
				"DO $kg$ BEGIN IF EXISTS (SELECT 1 FROM " + q.String() + ") THEN RAISE EXCEPTION '" + tableNotEmpty + "'; END IF; END $kg$",
				"DROP TABLE " + q.String(), "COMMIT"})
			switch {
			case err == nil:
				fate[o.Name] = "dropped"
			case strings.Contains(err.Error(), tableNotEmpty):
				fate[o.Name] = ""
				held = append(held, o.Name)
			default:
				return fmt.Errorf("dropping %s: %w", o.Name, err)
			}
		}
	}
	for _, o := range left {
		if state := fate[o.Name]; state != "" {
			if err := d.Run.PutObject(ctx, mirrorID, "target", o.Kind, o.Name, state); err != nil {
				return err
			}
		}
	}
	if len(held) > 0 {
		return problem.New(problem.Conflict, "The mirror still guards tables that hold rows: "+strings.Join(held, ", ")+". Release the tables of the mirror (they keep their rows), then remove it again.")
	}
	if !noDatabase {
		d.dropMirrorRoles(ctx, m)
	}
	return nil
}

// dropMirrorRoles removes the roles of a mirror that guards no table any more. It is best effort: the roles are not recorded objects, and a role that cannot be dropped
// does not keep the record of the mirror.
func (d *Driver) dropMirrorRoles(ctx context.Context, m cdcstore.Mirror) {
	steps, err := cdcguard.DropRoleSteps(cdcguard.Spec{MirrorID: m.ID, ServiceRole: d.ServiceRole})
	if err != nil {
		return
	}
	var stmts []string
	for _, s := range steps {
		if s.Kind != "membership" { // DROP ROLE ends the membership, and revoking it from a role that is gone would fail
			stmts = append(stmts, s.SQL)
		}
	}
	servers, err := d.Nodes.Servers(ctx, m.Database)
	if err != nil {
		return
	}
	for _, srv := range servers {
		_ = d.Nodes.Exec(ctx, m.Database, srv, stmts)
	}
}

// noSuchDatabase is true when the server answered that the database does not exist: nothing that was made in it is left.
func noSuchDatabase(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "3D000"
}
