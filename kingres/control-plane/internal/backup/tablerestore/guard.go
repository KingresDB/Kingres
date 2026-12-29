// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package tablerestore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/codereach"
)

// A restore of one table that a superuser loads makes no default, generated column, constraint or index that reaches code (a function, an operator, an operator class
// or a type) that a role which is not a superuser owns: it is left out and listed in the report with the statement that adds it. Each object is looked up twice with
// pg_depend: in the scratch instance as it was, and in the live database as it is now, there through a check constraint that is added NOT VALID, which PostgreSQL
// reads and records without running anything.

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const (
	classType       = "pg_catalog.pg_type"
	classDefault    = "pg_catalog.pg_attrdef"
	classConstraint = "pg_catalog.pg_constraint"
	classIndex      = "pg_catalog.pg_class"
)

func ownerIsNotSuper(class, catalog, owner string) string {
	return "(r.classid = 'pg_catalog." + class + "'::pg_catalog.regclass AND EXISTS (SELECT 1 FROM pg_catalog." + catalog + " x JOIN pg_catalog.pg_roles o ON o.oid = x." + owner +
		" WHERE x.oid = r.objid AND NOT o.rolsuper))"
}

var codeSQL = "WITH RECURSIVE seed(classid, objid) AS (SELECT $1::pg_catalog.text::pg_catalog.regclass::pg_catalog.oid, $2::pg_catalog.oid),\n" +
	codereach.CTE("$3::pg_catalog.oid") + `
SELECT pg_catalog.pg_describe_object(r.classid, r.objid, 0) FROM reach r WHERE r.objid <> 0 AND (` +
	ownerIsNotSuper("pg_proc", "pg_proc", "proowner") + " OR " + ownerIsNotSuper("pg_operator", "pg_operator", "oprowner") + " OR " +
	ownerIsNotSuper("pg_opclass", "pg_opclass", "opcowner") + " OR " + ownerIsNotSuper("pg_opfamily", "pg_opfamily", "opfowner") + " OR " +
	`(r.classid = 'pg_catalog.pg_type'::pg_catalog.regclass AND EXISTS (SELECT 1 FROM pg_catalog.pg_type x JOIN pg_catalog.pg_roles o ON o.oid = x.typowner
		WHERE x.oid = r.objid AND x.typtype = 'b' AND x.typcategory <> 'A' AND NOT o.rolsuper))) LIMIT 1`

// codeBehind returns the first object that the catalog object reaches and that a role which is not a superuser owns, or "". The walk does not enter the table rel.
func codeBehind(ctx context.Context, q querier, class string, oid, rel uint32) (string, error) {
	if oid == 0 {
		return "", nil
	}
	var what string
	err := q.QueryRow(ctx, codeSQL, class, oid, rel).Scan(&what)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return what, err
}

func because(what string) string {
	return "it reaches " + what + ", which a role that is not a superuser owns"
}

func changedWhileLoading(object string) error {
	return fmt.Errorf("%s reaches code of a role that is not a superuser, which changed while the table was loaded: repeat the restore", object)
}

// plainTypes replaces, in cols, a column type that reaches such code: a domain becomes its base type. Another kind of type cannot be replaced, and is refused.
func plainTypes(ctx context.Context, src *pgx.Conn, tx pgx.Tx, rel uint32, cols []column, leftOut *[]string, to Object) error {
	for i := range cols {
		c := &cols[i]
		inSource, err := codeBehind(ctx, src, classType, c.typOID, rel)
		if err != nil {
			return err
		}
		declared := c.typ
		for {
			var live uint32
			if err := tx.QueryRow(ctx, `SELECT coalesce(pg_catalog.to_regtype($1::pg_catalog.text)::pg_catalog.oid, 0::pg_catalog.oid)`, c.typ).Scan(&live); err != nil {
				return err
			}
			what, err := codeBehind(ctx, tx, classType, live, 0)
			if err != nil {
				return err
			}
			if what == "" && (inSource == "" || declared != c.typ) {
				break
			}
			var base string
			err = tx.QueryRow(ctx, `SELECT CASE WHEN t.typtype = 'd' THEN pg_catalog.format_type(t.typbasetype, t.typtypmod)
					ELSE pg_catalog.format_type(e.typbasetype, e.typtypmod) || '[]' END
				FROM pg_catalog.pg_type t LEFT JOIN pg_catalog.pg_type e ON e.oid = t.typelem AND t.typcategory = 'A'
				WHERE t.oid = $1 AND (t.typtype = 'd' OR e.typtype = 'd')`, live).Scan(&base)
			if errors.Is(err, pgx.ErrNoRows) {
				if what == "" {
					break
				}
				return fmt.Errorf("the type %s of column %s: %s; restore the table as the role that owns it", declared, c.name, because(what))
			}
			if err != nil {
				return err
			}
			c.typ = base
		}
		if c.typ != declared {
			what := inSource
			if what == "" {
				what = "code of its domain"
			}
			*leftOut = append(*leftOut, fmt.Sprintf("the domain %s of column %s of %s (the column has the type %s): %s", declared, c.name, to, c.typ, because(what)))
		}
	}
	return nil
}

// probe says what the expressions would reach in the live database, on the table rel (quoted name to). Nothing is evaluated.
func probe(ctx context.Context, tx pgx.Tx, to Object, expr string) (string, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return "", err
	}
	// the constraint goes away with the savepoint
	defer func() { _ = sp.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := sp.Exec(ctx, "ALTER TABLE "+to.quoted()+" ADD CONSTRAINT kingres_restore_probe CHECK (ROW("+expr+") IS NOT NULL) NOT VALID"); err != nil {
		return "", err
	}
	var rel, con uint32
	if err := sp.QueryRow(ctx, `SELECT conrelid, oid FROM pg_catalog.pg_constraint WHERE conrelid = $1::pg_catalog.text::pg_catalog.regclass AND conname = 'kingres_restore_probe'`,
		to.quoted()).Scan(&rel, &con); err != nil {
		return "", err
	}
	return codeBehind(ctx, sp, classConstraint, con, rel)
}

// checkExpressions takes out of cols the defaults and generated expressions that reach such code. A generated column becomes a plain column, whose values are copied.
func checkExpressions(ctx context.Context, src *pgx.Conn, tx pgx.Tx, rel uint32, cols []column, to Object, owner string, leftOut *[]string) error {
	// a table with the same columns and nothing else, to read the expressions on; it goes away with the savepoint
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = sp.Rollback(context.WithoutCancel(ctx)) }()
	bare := make([]column, len(cols))
	for i, c := range cols {
		bare[i] = column{name: c.name, typ: c.typ}
	}
	if _, err := sp.Exec(ctx, createSQL(to, bare, nil)); err != nil {
		return fmt.Errorf("creating %s: %w", to, err)
	}
	for i := range cols {
		c := &cols[i]
		if c.def == "" || c.identity != "" || c.generated != "s" && usesSequence(c.def) {
			continue
		}
		what, err := codeBehind(ctx, src, classDefault, c.defOID, rel)
		if err != nil {
			return err
		}
		if what == "" {
			if what, err = probe(ctx, sp, to, c.def); err != nil {
				return fmt.Errorf("the expression of column %s: %w", c.name, err)
			}
		}
		if what == "" {
			continue
		}
		col := pgx.Identifier{c.name}.Sanitize()
		if c.generated == "s" {
			*leftOut = append(*leftOut, fmt.Sprintf("the generated expression of column %s of %s (the column is a plain column with the values it had): %s. %s", c.name, to, because(what),
				addIt(to, owner, "ALTER TABLE "+to.quoted()+" DROP COLUMN "+col+", ADD COLUMN "+col+" "+c.typ+" GENERATED ALWAYS AS ("+c.def+") STORED")))
		} else {
			*leftOut = append(*leftOut, fmt.Sprintf("the default of column %s of %s: %s. %s", c.name, to, because(what),
				addIt(to, owner, "ALTER TABLE "+to.quoted()+" ALTER COLUMN "+col+" SET DEFAULT "+c.def)))
		}
		c.def, c.generated = "", ""
	}
	return nil
}

func addIt(to Object, owner, stmt string) string {
	return "To add it, give the table to its owner (ALTER TABLE " + to.quoted() + " OWNER TO " + pgx.Identifier{owner}.Sanitize() + ") and run as that role: " + stmt
}
