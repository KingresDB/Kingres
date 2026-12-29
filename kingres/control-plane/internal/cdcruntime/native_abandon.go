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

// tableNotEmpty and tableChanged mark the refusals of the statement that drops a table only while the mirror guards it and it holds no row.
const (
	tableNotEmpty = "kingres_mirror_table_not_empty"
	tableChanged  = "kingres_mirror_table_changed"
)

// dropLockTimeout bounds the wait for the lock of a table that is dropped, so that the removal does not stand behind a long transaction of somebody else.
const dropLockTimeout = "10s"

// codeTableLeft is the journal code of a table that a failed start made and the mirror never guarded.
const codeTableLeft = "target_table_not_guarded"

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
	planned := map[string]bool{}
	for _, o := range left {
		if o.Kind == "table" && o.State == "planned" {
			planned[o.Name] = true
		}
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
	var held, unguarded []string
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
		case owner != cdcguard.OwnerRole(m.ID) && owner == d.ServiceRole && planned[o.Name]:
			// the start made the table and failed before it was guarded (the distribution was refused): it is not the mirror's to drop, and it is not left behind unsaid
			fate[o.Name] = ""
			unguarded = append(unguarded, o.Name)
		case owner != cdcguard.OwnerRole(m.ID):
			fate[o.Name] = "left"
		default:
			q, err := sqlx.QualifiedIdent(t[0], t[1])
			if err != nil {
				return err
			}
			err = d.dropEmptyGuarded(ctx, m, q.String())
			switch {
			case err == nil:
				fate[o.Name] = "dropped"
			case strings.Contains(err.Error(), tableNotEmpty):
				fate[o.Name] = ""
				held = append(held, o.Name)
			default:
				return dropProblem(o.Name, err)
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
	var said []string
	if len(held) > 0 {
		said = append(said, "The mirror still guards tables that hold rows: "+strings.Join(held, ", ")+". Release them (kingres-cli cdc mirror release "+m.Database+" --table "+strings.Join(held, ",")+
			" --yes); they keep their rows. Then remove the mirror again.")
	}
	if len(unguarded) > 0 {
		if err := d.Records.AppendEvent(ctx, mirrorID, codeTableLeft, "", map[string]any{"tables": unguarded}); err != nil {
			return err
		}
		said = append(said, "The failed start made these tables and did not guard them: "+strings.Join(unguarded, ", ")+" (database "+m.Database+
			"). They are not dropped by the removal. Drop them, or give them another owner to keep them (ALTER TABLE ... OWNER TO ...), then remove the mirror again.")
	}
	if len(said) > 0 {
		return problem.New(problem.Conflict, strings.Join(said, " "))
	}
	if !noDatabase {
		d.dropMirrorRoles(ctx, m)
	}
	return nil
}

// dropEmptyGuarded drops a table in one transaction that holds its lock, only while the mirror still guards it and it holds no row. row_security is off so that a policy
// cannot hide rows from the test: the statement fails instead.
func (d *Driver) dropEmptyGuarded(ctx context.Context, m cdcstore.Mirror, table string) error {
	lit, err := sqlx.QuoteLiteral(table)
	if err != nil {
		return err
	}
	owner, err := sqlx.QuoteLiteral(cdcguard.OwnerRole(m.ID))
	if err != nil {
		return err
	}
	return d.Nodes.Router(ctx, m.Database, []string{"BEGIN", "SET LOCAL lock_timeout = '" + dropLockTimeout + "'", "SET LOCAL row_security = off",
		"LOCK TABLE " + table + " IN ACCESS EXCLUSIVE MODE",
		"DO $kg$ BEGIN IF (SELECT pg_catalog.pg_get_userbyid(relowner)::text FROM pg_catalog.pg_class WHERE oid = pg_catalog.to_regclass(" + lit + ")) IS DISTINCT FROM " + owner +
			" THEN RAISE EXCEPTION '" + tableChanged + "'; END IF; IF EXISTS (SELECT 1 FROM " + table + ") THEN RAISE EXCEPTION '" + tableNotEmpty + "'; END IF; END $kg$",
		"DROP TABLE " + table, "COMMIT"})
}

// dropProblem says what to do about a table that could not be dropped.
func dropProblem(table string, err error) error {
	var pe *pgconn.PgError
	switch {
	case strings.Contains(err.Error(), tableChanged):
		return problem.New(problem.Conflict, "The owner of the table "+table+" changed while the mirror was removed; remove it again.")
	case errors.As(err, &pe) && pe.Code == "55P03":
		return problem.New(problem.Conflict, "The table "+table+" is in use and could not be locked in "+dropLockTimeout+"; end the transactions that use it and remove the mirror again.")
	case errors.As(err, &pe) && pe.Code == "2BP01":
		return problem.New(problem.Conflict, "Other objects depend on the table "+table+" ("+clipText(pe.Detail)+"). Drop or change them, or release the table (kingres-cli cdc mirror release), then remove the mirror again.")
	}
	return fmt.Errorf("dropping %s: %w", table, err)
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
