// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// Column defaults at the cutover (issue 121). A mirror's tables have no defaults while rows are replicated, so no replicated row can get a default in place of a value of
// the source. The plan says which defaults the cutover sets and lists every other one; the cutover sets exactly those of the confirmed plan after the verification; a
// cancel takes them away again.

// defaultNote is one line of notCarried. The text of the source is shortened and freed of control characters: it is shown, never run.
func defaultNote(table, column, expression, why string) string {
	e := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, expression)
	if r := []rune(e); len(r) > 100 {
		e = string(r[:100]) + "..."
	}
	return table + ": default of column " + column + " (" + e + "): " + why
}

// planDefaults decides for every default of the source whether the cutover sets it.
func (d *Driver) planDefaults(ctx context.Context, m cdcstore.Mirror, p *cutPlan) error {
	if len(p.Cat.Defaults) == 0 {
		return nil
	}
	// a column that the cutover makes an identity column gets its values from that
	identity := map[string]bool{}
	for _, s := range p.Seqs {
		if s.Disp == cdccutover.DispSet {
			identity[s.Seq.Table+"|"+s.Seq.Column] = true
		}
		// the line of a column that takes NULL is written with its sequence
		if _, why := cdccutover.ClassifySequence(s.Seq.SourceSequence); why == "nullable_column" {
			identity[s.Seq.Table+"|"+s.Seq.Column] = true
		}
	}
	var tc *pgx.Conn
	defer func() {
		if tc != nil {
			_ = tc.Close(context.WithoutCancel(ctx))
		}
	}()
	for _, df := range p.Cat.Defaults {
		rec, ok := p.ByName[df.Table]
		if !ok || rec.State == "excluded" || rec.State == "released" || identity[df.Table+"|"+df.Column] {
			continue
		}
		note := func(why string) {
			p.Plan.NotCarried = append(p.Plan.NotCarried, defaultNote(df.Table, df.Column, df.Source.Expression, why))
		}
		if df.UserObject {
			note("it uses a sequence, function or type of the source that the target does not have")
			continue
		}
		if tc == nil {
			var err error
			if tc, err = d.Target(ctx, m.Database); err != nil {
				return fmt.Errorf("the target: %w", err)
			}
		}
		tq, err := sqlx.QualifiedIdent(rec.TargetSchema, rec.TargetTable)
		if err != nil {
			return err
		}
		// the type of the target column, from the target's own catalog: the names of the source's types are not put into a statement
		var colType string
		var has bool
		err = tc.QueryRow(ctx, `SELECT pg_catalog.format_type(atttypid, atttypmod), atthasdef OR attidentity <> '' FROM pg_catalog.pg_attribute WHERE attrelid = $1::pg_catalog.text::pg_catalog.regclass AND attname = $2 AND attnum > 0 AND NOT attisdropped`, tq.String(), df.Column).Scan(&colType, &has)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // the column is not on the target (excluded)
		}
		if err != nil {
			return fmt.Errorf("the column %s of %s: %w", df.Column, tq, err)
		}
		expr, ok, why := cdcmap.TranslateDefault(p.Plan.Kind, df.Source, colType)
		if !ok {
			note(why)
			continue
		}
		if expr == "" {
			continue // DEFAULT NULL
		}
		if has {
			note("the target column has a default or identity already, which is kept")
			continue
		}
		if rec.Kind == "reference" && !cdcmap.DefaultIsConstant(expr) {
			note("on a reference table an INSERT that leaves out a column with such a default is refused, because every server has to write the same row")
			continue
		}
		// the target's own reading of the value, with no row: a constant that does not fit the column is found here and not in the middle of the cutover
		if _, err := tc.Exec(ctx, "SELECT CAST("+expr+" AS "+colType+")"); err != nil {
			var pe *pgconn.PgError
			if !errors.As(err, &pe) {
				return fmt.Errorf("checking the default of %s of %s: %w", df.Column, tq, err)
			}
			note("the target refuses it: " + pe.Message)
			continue
		}
		p.Plan.Defaults = append(p.Plan.Defaults, cdccutover.PlanDefault{Table: df.Table, Column: df.Column, Expression: expr})
	}
	return nil
}

// confirmedDefaults are the defaults of the plan that the administrator confirmed.
func confirmedDefaults(cut cdcstore.Cutover) ([]cdccutover.PlanDefault, error) {
	if len(cut.Plan) == 0 {
		return nil, nil
	}
	var pl cdccutover.Plan
	if err := json.Unmarshal(cut.Plan, &pl); err != nil {
		return nil, err
	}
	return pl.Defaults, nil
}

// defaultTarget is the quoted target table and column of a planned default; ok is false when the table is not mirrored any more.
func defaultTarget(byName map[string]cdcstore.TableRecord, df cdccutover.PlanDefault) (table, column string, ok bool, err error) {
	rec, found := byName[df.Table]
	if !found || rec.State == "excluded" || rec.State == "released" {
		return "", "", false, nil
	}
	tq, err := sqlx.QualifiedIdent(rec.TargetSchema, rec.TargetTable)
	if err != nil {
		return "", "", false, err
	}
	cq, err := sqlx.NewIdent(df.Column)
	if err != nil {
		return "", "", false, err
	}
	return tq.String(), cq.String(), true, nil
}

// defaultKind is the kind of the object record of a default that a cutover set. The name is the JSON array [schema, table, column, expression] with the expression as the
// target itself writes it, so that a repeat of the step and a cancel know their own work from a default that somebody else set.
const defaultKind = "column_default"

type defaultRecord struct {
	Name                              string
	Schema, Table, Column, Expression string
}

func defaultRecordName(schema, table, column, expression string) string {
	b, _ := json.Marshal([]string{schema, table, column, expression})
	return string(b)
}

// ownDefaults are the records of defaults that are set, or were about to be, by a cutover of this mirror and were not taken back.
func (d *Driver) ownDefaults(ctx context.Context, mirrorID int64) ([]defaultRecord, error) {
	objs, err := d.Cut.ListObjects(ctx, mirrorID, defaultKind)
	if err != nil {
		return nil, err
	}
	var out []defaultRecord
	for _, o := range objs {
		if o.Side != "target" || o.State != "planned" && o.State != "created" {
			continue
		}
		var p []string
		if err := json.Unmarshal([]byte(o.Name), &p); err != nil || len(p) != 4 {
			return nil, fmt.Errorf("the record of a column default is not readable: %s", clipText(o.Name))
		}
		out = append(out, defaultRecord{Name: o.Name, Schema: p[0], Table: p[1], Column: p[2], Expression: p[3]})
	}
	return out, nil
}

// targetDefault reads the default of a column of the target as the target writes it now ("" when there is none). found is false when the table or column does not exist;
// identity says that the column is an identity column.
func targetDefault(ctx context.Context, tx pgx.Tx, table, column string) (expression string, identity, found bool, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(pg_catalog.pg_get_expr(d.adbin, d.adrelid), ''), a.attidentity <> '' FROM pg_catalog.pg_attribute a
LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE a.attrelid = pg_catalog.to_regclass($1) AND a.attname = $2 AND a.attnum > 0 AND NOT a.attisdropped`, table, column).Scan(&expression, &identity)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	return expression, identity, err == nil, err
}

func (d *Driver) reportKeptDefault(ctx context.Context, mirrorID int64, table, column, why string) {
	if d.Run != nil {
		_ = d.Run.AppendEvent(ctx, mirrorID, "column_default_kept", table, map[string]any{"column": column, "why": why})
	}
}

// cutoverDefaults sets the confirmed defaults on the target (through the router, which carries them to every server). A column that has a default which this cutover did
// not set is left as it is and reported.
func (d *Driver) cutoverDefaults(ctx context.Context, m cdcstore.Mirror, cut cdcstore.Cutover, pl *cutPlan) error {
	defs, err := confirmedDefaults(cut)
	if err != nil || len(defs) == 0 {
		return err
	}
	own, err := d.ownDefaults(ctx, m.ID)
	if err != nil {
		return err
	}
	tc, err := d.Target(ctx, m.Database)
	if err != nil {
		return fmt.Errorf("the target: %w", err)
	}
	defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
	for _, df := range defs {
		table, column, ok, err := defaultTarget(pl.ByName, df)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		rec := pl.ByName[df.Table]
		if err := d.setDefault(ctx, m, tc, rec, df, table, column, own); err != nil {
			return err
		}
	}
	return nil
}

// setDefault sets one default so that a stop at any point can be repeated: the ALTER and the reading of what the target made of it are one transaction of the target, the
// record "planned" with that reading is written before the commit, and "created" after it.
func (d *Driver) setDefault(ctx context.Context, m cdcstore.Mirror, tc *pgx.Conn, rec cdcstore.TableRecord, df cdccutover.PlanDefault, table, column string, own []defaultRecord) error {
	tx, err := tc.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := cdcnative.PinDeparse(ctx, tx); err != nil {
		return err
	}
	have, identity, found, err := targetDefault(ctx, tx, table, df.Column)
	if err != nil {
		return fmt.Errorf("the default of %s.%s: %w", df.Table, df.Column, err)
	}
	if !found {
		return nil
	}
	if have != "" || identity {
		for _, r := range own {
			if r.Schema == rec.TargetSchema && r.Table == rec.TargetTable && r.Column == df.Column && r.Expression == have {
				return d.Cut.PutObject(ctx, m.ID, "target", defaultKind, r.Name, "created")
			}
		}
		d.reportKeptDefault(ctx, m.ID, df.Table, df.Column, "the column of the target has a default or identity that the cutover did not set; it is kept")
		return nil
	}
	refused := func(err error) error {
		return d.failCut(ctx, m.ID, problem.New(problem.Conflict, "The default of "+df.Table+"."+df.Column+" could not be set on the target: "+clipText(err.Error())))
	}
	if _, err := tx.Exec(ctx, "ALTER TABLE "+table+" ALTER COLUMN "+column+" SET DEFAULT "+df.Expression); err != nil {
		return refused(err)
	}
	made, _, _, err := targetDefault(ctx, tx, table, df.Column)
	if err != nil {
		return fmt.Errorf("the default of %s.%s: %w", df.Table, df.Column, err)
	}
	if made == "" {
		return nil // the target keeps no default for this value
	}
	name := defaultRecordName(rec.TargetSchema, rec.TargetTable, df.Column, made)
	if err := d.Cut.PutObject(ctx, m.ID, "target", defaultKind, name, "planned"); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return refused(err)
	}
	return d.Cut.PutObject(ctx, m.ID, "target", defaultKind, name, "created")
}

// dropDefaults takes away the defaults that a cancelled cutover set, and only those: a default that is not the recorded one any more is somebody else's and stays.
func (d *Driver) dropDefaults(ctx context.Context, m cdcstore.Mirror, tc *pgx.Conn) error {
	own, err := d.ownDefaults(ctx, m.ID)
	if err != nil {
		return err
	}
	for _, r := range own {
		state, err := d.dropDefault(ctx, tc, r)
		if err != nil {
			return fmt.Errorf("removing the default of %s.%s.%s: %w", r.Schema, r.Table, r.Column, err)
		}
		if state == "left" {
			d.reportKeptDefault(ctx, m.ID, r.Schema+"."+r.Table, r.Column, "the default was changed after the cutover set it; the cancel keeps it")
		}
		if err := d.Cut.PutObject(ctx, m.ID, "target", defaultKind, r.Name, state); err != nil {
			return err
		}
	}
	return nil
}

func (d *Driver) dropDefault(ctx context.Context, tc *pgx.Conn, r defaultRecord) (string, error) {
	table, err := sqlx.QualifiedIdent(r.Schema, r.Table)
	if err != nil {
		return "", err
	}
	column, err := sqlx.NewIdent(r.Column)
	if err != nil {
		return "", err
	}
	tx, err := tc.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := cdcnative.PinDeparse(ctx, tx); err != nil {
		return "", err
	}
	have, _, found, err := targetDefault(ctx, tx, table.String(), r.Column)
	switch {
	case err != nil:
		return "", err
	case !found || have == "":
		return "dropped", nil
	case have != r.Expression:
		return "left", nil
	}
	if _, err := tx.Exec(ctx, "ALTER TABLE "+table.String()+" ALTER COLUMN "+column.String()+" DROP DEFAULT"); err != nil {
		return "", err
	}
	return "dropped", tx.Commit(ctx)
}
