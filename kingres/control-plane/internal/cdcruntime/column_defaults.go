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

// cutoverDefaults sets the confirmed defaults on the target (through the router, which carries them to every server). Setting a default again changes nothing.
func (d *Driver) cutoverDefaults(ctx context.Context, m cdcstore.Mirror, cut cdcstore.Cutover, pl *cutPlan) error {
	defs, err := confirmedDefaults(cut)
	if err != nil || len(defs) == 0 {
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
		if _, err := tc.Exec(ctx, "ALTER TABLE "+table+" ALTER COLUMN "+column+" SET DEFAULT "+df.Expression); err != nil {
			return d.failCut(ctx, m.ID, problem.New(problem.Conflict, "The default of "+df.Table+"."+df.Column+" could not be set on the target: "+clipText(err.Error())))
		}
	}
	return nil
}

// dropDefaults takes away the defaults that a cancelled cutover set: the mirror replicates again into tables as it made them.
func (d *Driver) dropDefaults(ctx context.Context, m cdcstore.Mirror, tc *pgx.Conn) error {
	cut, err := d.Cut.OpenCutover(ctx, m.ID)
	if err != nil {
		return err
	}
	defs, err := confirmedDefaults(cut)
	if err != nil || len(defs) == 0 {
		return err
	}
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return err
	}
	byName := map[string]cdcstore.TableRecord{}
	for _, r := range recs {
		byName[srcName(r)] = r
	}
	for _, df := range defs {
		table, column, ok, err := defaultTarget(byName, df)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if _, err := tc.Exec(ctx, "ALTER TABLE "+table+" ALTER COLUMN "+column+" DROP DEFAULT"); err != nil {
			return fmt.Errorf("removing the default of %s.%s: %w", df.Table, df.Column, err)
		}
	}
	return nil
}
