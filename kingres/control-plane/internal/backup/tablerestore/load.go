// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package tablerestore restores one table, or one database, from a backup (design 15): the instance is restored to a scratch directory at the wanted point, the
// object is read from the paused scratch instance and loaded into the live cluster under a new name. The request has no way to name an existing object (R12): nothing
// is ever overwritten, and a name that is taken is refused. A table is loaded in one transaction, so a failure leaves nothing; a database is made new and dropped when
// it fails.
//
// This step restores what lives on one instance: ordinary tables of a database that has no distributed table. A distributed table needs a scratch of every group and the
// catalogue at the point (design 15.2); it is refused here with a message that says so, never half restored.
package tablerestore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Object names a table.
type Object struct {
	Schema, Table string
}

func (o Object) String() string { return o.Schema + "." + o.Table }

func (o Object) quoted() string { return pgx.Identifier{o.Schema, o.Table}.Sanitize() }

// Report says what a restore did and what it did not.
type Report struct {
	// Tables are the tables that were restored, with their rows.
	Tables []TableReport `json:"tables"`
	// NotRestored lists what the restore leaves out, in words (design 15.4: owners, grants, functions, triggers, sequences, foreign keys).
	NotRestored []string `json:"notRestored"`
	// Notes are things the reader of the report should know, for example that a table that was a ledger table is not one any more (B-j).
	Notes []string `json:"notes,omitempty"`
}

// TableReport is one restored table.
type TableReport struct {
	From Object `json:"from"`
	To   Object `json:"to"`
	Rows int64  `json:"rows"`
	// Indexes and Constraints count what was made again.
	Indexes     int `json:"indexes"`
	Constraints int `json:"constraints"`
	// LeftOut is what was not made because of who owns its code; it is part of NotRestored.
	LeftOut []string `json:"-"`
}

// Errors.
var (
	ErrDistributed = errors.New("the table is a distributed table, or a part of one: its restore needs the scratch instances of every group at one restore point and is not part of this step")
	ErrNotTable    = errors.New("only an ordinary table can be restored")
	ErrExists      = errors.New("the new name is taken: a restore never overwrites an object")
)

type column struct {
	name, typ, def, generated, identity string
	notNull                             bool
	typOID, defOID                      uint32
}

func usesSequence(def string) bool { return strings.Contains(strings.ToLower(def), "nextval(") }

func fixedNotes(r *Report) {
	r.NotRestored = []string{"owners and grants", "functions, procedures and triggers", "sequences and the defaults that use them (a column that took its value from a sequence is a plain column)", "foreign keys",
		"policies and comments", "views, materialized views and extensions"}
}

// inspect checks that the source is an ordinary, undistributed table and reads its columns. A distributed table is named as one before it is judged by its relkind: its root is
// a partitioned table on the group, and "not an ordinary table" is not what a person who asked for a distributed table needs to read.
func inspect(ctx context.Context, src *pgx.Conn, o Object) (oid uint32, cols []column, err error) {
	var kind string
	err = src.QueryRow(ctx, `SELECT c.oid, c.relkind::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2`, o.Schema, o.Table).Scan(&oid, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, fmt.Errorf("the table %s does not exist at that point", o)
	}
	if err != nil {
		return 0, nil, err
	}
	var hasDist bool
	if err := src.QueryRow(ctx, `SELECT to_regclass('kingres.dist_table') IS NOT NULL`).Scan(&hasDist); err != nil {
		return 0, nil, err
	}
	if hasDist {
		var dist bool
		if err := src.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres.dist_table WHERE relid::oid = $1::oid)`, oid).Scan(&dist); err != nil {
			return 0, nil, err
		}
		if dist {
			return 0, nil, fmt.Errorf("%w: %s", ErrDistributed, o)
		}
	}
	var partitioned bool
	if err := src.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_inherits WHERE inhrelid = $1) OR EXISTS (SELECT 1 FROM pg_inherits WHERE inhparent = $1)`, oid).Scan(&partitioned); err != nil {
		return 0, nil, err
	}
	if kind != "r" || partitioned {
		return 0, nil, fmt.Errorf("%w: %s is not one (or it is partitioned, or a partition)", ErrNotTable, o)
	}
	rows, err := src.Query(ctx, `SELECT a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull, coalesce(pg_get_expr(d.adbin, d.adrelid), ''), a.attgenerated::text, a.attidentity::text, a.atttypid, coalesce(d.oid, 0::oid)
		FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		WHERE a.attrelid = $1 AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum`, oid)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.name, &c.typ, &c.notNull, &c.def, &c.generated, &c.identity, &c.typOID, &c.defOID); err != nil {
			return 0, nil, err
		}
		cols = append(cols, c)
	}
	return oid, cols, rows.Err()
}

// createSQL is the CREATE TABLE of the new table. A default that takes its value from a sequence is left out and a generated column keeps its expression; an identity
// column becomes a plain column with no default, so that the values that were read are the values that are written.
func createSQL(to Object, cols []column, notes *[]string) string {
	var parts []string
	for _, c := range cols {
		p := pgx.Identifier{c.name}.Sanitize() + " " + c.typ
		switch {
		case c.generated == "s":
			p += " GENERATED ALWAYS AS (" + c.def + ") STORED"
		case c.identity != "":
			*notes = append(*notes, "the identity column "+c.name+" is a plain column in the new table")
		case c.def != "" && usesSequence(c.def):
			// the sequence is not restored: the column keeps its values and loses the default
		case c.def != "":
			p += " DEFAULT " + c.def
		}
		if c.notNull {
			p += " NOT NULL"
		}
		parts = append(parts, p)
	}
	return "CREATE TABLE " + to.quoted() + " (" + strings.Join(parts, ", ") + ")"
}

var indexRE = regexp.MustCompile(`^(CREATE (?:UNIQUE )?INDEX )("(?:[^"]|"")+"|[^\s"]+)( ON )("(?:[^"]|"")+"(?:\."(?:[^"]|"")+")?|[^\s"]+(?:\.[^\s"]+)?)( .*)$`)

func truncate63(s string) string {
	if len(s) > 63 {
		return s[:63]
	}
	return s
}

// copyData streams the rows of the source table to the new table. Generated columns are not copied (the target computes them).
func copyData(ctx context.Context, src, dst *pgx.Conn, from, to Object, cols []column) (int64, error) {
	var names []string
	for _, c := range cols {
		if c.generated == "s" {
			continue
		}
		names = append(names, pgx.Identifier{c.name}.Sanitize())
	}
	list := strings.Join(names, ", ")
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := src.PgConn().CopyTo(ctx, pw, "COPY (SELECT "+list+" FROM ONLY "+from.quoted()+") TO STDOUT")
		pw.CloseWithError(err)
		done <- err
	}()
	tag, err := dst.PgConn().CopyFrom(ctx, pr, "COPY "+to.quoted()+" ("+list+") FROM STDIN")
	_ = pr.CloseWithError(err)
	rerr := <-done
	if err != nil {
		return 0, fmt.Errorf("loading %s: %w", to, err)
	}
	if rerr != nil {
		return 0, fmt.Errorf("reading %s from the scratch instance: %w", from, rerr)
	}
	return tag.RowsAffected(), nil
}

// Table restores one table of the scratch connection src into the connection dst as the new table to, in one transaction. The new schema must exist and the new name
// must be free. It returns what it made. When the role of dst is a superuser, what reaches code of a role that is not one is left out (TableReport.LeftOut).
func Table(ctx context.Context, src, dst *pgx.Conn, from, to Object) (TableReport, []string, error) {
	var super bool
	if err := dst.QueryRow(ctx, `SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user`).Scan(&super); err != nil {
		return TableReport{}, nil, err
	}
	return load(ctx, src, dst, from, to, super)
}

// load is Table; guarded says that the code behind each expression is looked at (guard.go).
func load(ctx context.Context, src, dst *pgx.Conn, from, to Object, guarded bool) (TableReport, []string, error) {
	var notes []string
	oid, cols, err := inspect(ctx, src, from)
	if err != nil {
		return TableReport{}, nil, err
	}
	var exists bool
	if err := dst.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, to.quoted()).Scan(&exists); err != nil {
		return TableReport{}, nil, fmt.Errorf("the new name %s: %w", to, err)
	}
	if exists {
		return TableReport{}, nil, fmt.Errorf("%w: %s", ErrExists, to)
	}
	var schemaOK bool
	if err := dst.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, to.Schema).Scan(&schemaOK); err != nil {
		return TableReport{}, nil, err
	}
	if !schemaOK {
		return TableReport{}, nil, fmt.Errorf("the schema %s does not exist in the target database", to.Schema)
	}
	tx, err := dst.Begin(ctx)
	if err != nil {
		return TableReport{}, nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rep := TableReport{From: from, To: to}
	var owner string
	if guarded {
		if err := src.QueryRow(ctx, `SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = $1`, oid).Scan(&owner); err != nil {
			return TableReport{}, nil, err
		}
		if err := plainTypes(ctx, src, tx, oid, cols, &rep.LeftOut, to); err != nil {
			return TableReport{}, nil, err
		}
		if err := checkExpressions(ctx, src, tx, oid, cols, to, owner, &rep.LeftOut); err != nil {
			return TableReport{}, nil, err
		}
	}
	if _, err := tx.Exec(ctx, createSQL(to, cols, &notes)); err != nil {
		return TableReport{}, nil, fmt.Errorf("creating %s: %w", to, err)
	}
	var newOID uint32
	if err := tx.QueryRow(ctx, `SELECT $1::pg_catalog.text::pg_catalog.regclass::pg_catalog.oid`, to.quoted()).Scan(&newOID); err != nil {
		return TableReport{}, nil, err
	}
	// made looks at an object of the new table as it was recorded
	made := func(class, object, sql string) error {
		if !guarded {
			return nil
		}
		rows, err := tx.Query(ctx, sql, newOID)
		if err != nil {
			return err
		}
		oids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			return err
		}
		for _, id := range oids {
			what, err := codeBehind(ctx, tx, class, id, newOID)
			if err != nil {
				return err
			}
			if what != "" {
				return changedWhileLoading(object)
			}
		}
		return nil
	}
	if err := made(classDefault, "an expression of a column", `SELECT oid FROM pg_catalog.pg_attrdef WHERE adrelid = $1`); err != nil {
		return TableReport{}, nil, err
	}
	// keep looks, in the scratch instance and then in the live database, at what a constraint or an index reaches
	keep := func(class string, id, index uint32, exprs []string) (string, error) {
		what, err := codeBehind(ctx, src, class, id, oid)
		if err != nil || what != "" {
			return what, err
		}
		if what, err = codeBehind(ctx, src, classIndex, index, oid); err != nil || what != "" {
			return what, err
		}
		for _, e := range exprs {
			if e == "" {
				continue
			}
			if what, err = probe(ctx, tx, to, e); err != nil || what != "" {
				return what, err
			}
		}
		return "", nil
	}
	if rep.Rows, err = copyData(ctx, src, dst, from, to, cols); err != nil {
		return TableReport{}, nil, err
	}
	var srcRows int64
	if err := src.QueryRow(ctx, `SELECT count(*) FROM ONLY `+from.quoted()).Scan(&srcRows); err != nil {
		return TableReport{}, nil, err
	}
	if err := checkRows(from, srcRows, rep.Rows); err != nil {
		return TableReport{}, nil, err
	}
	// constraints (not the foreign keys: they name other tables), then the indexes that no constraint owns
	crows, err := src.Query(ctx, `SELECT k.conname, pg_get_constraintdef(k.oid), k.oid, coalesce(i.indexrelid, 0::oid), coalesce(pg_get_expr(k.conbin, k.conrelid), ''),
			coalesce(pg_get_expr(i.indexprs, i.indrelid), ''), coalesce(pg_get_expr(i.indpred, i.indrelid), '')
		FROM pg_constraint k LEFT JOIN pg_index i ON i.indexrelid = k.conindid AND i.indrelid = k.conrelid WHERE k.conrelid = $1 AND k.contype IN ('p', 'u', 'c', 'x') ORDER BY k.contype, k.conname`, oid)
	if err != nil {
		return TableReport{}, nil, err
	}
	type def struct {
		name, sql         string
		oid, index        uint32
		check, expr, pred string
	}
	var cons []def
	for crows.Next() {
		var d def
		if err := crows.Scan(&d.name, &d.sql, &d.oid, &d.index, &d.check, &d.expr, &d.pred); err != nil {
			crows.Close()
			return TableReport{}, nil, err
		}
		cons = append(cons, d)
	}
	crows.Close()
	for _, d := range cons {
		// the index of a primary key or a unique constraint is named like the constraint, and an index name is taken in its schema: the new table gives its own
		name := truncate63(to.Table + "_" + d.name)
		stmt := "ALTER TABLE " + to.quoted() + " ADD CONSTRAINT " + pgx.Identifier{name}.Sanitize() + " " + d.sql
		if guarded {
			what, err := keep(classConstraint, d.oid, d.index, []string{d.check, d.expr, d.pred})
			if err != nil {
				return TableReport{}, nil, fmt.Errorf("the constraint %s: %w", d.name, err)
			}
			if what != "" {
				rep.LeftOut = append(rep.LeftOut, fmt.Sprintf("the constraint %s of %s: %s. %s", d.name, to, because(what), addIt(to, owner, stmt)))
				continue
			}
		}
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return TableReport{}, nil, fmt.Errorf("the constraint %s: %w", d.name, err)
		}
		rep.Constraints++
	}
	if err := made(classConstraint, "a constraint", `SELECT oid FROM pg_catalog.pg_constraint WHERE conrelid = $1`); err != nil {
		return TableReport{}, nil, err
	}
	irows, err := src.Query(ctx, `SELECT c.relname, pg_get_indexdef(i.indexrelid), i.indexrelid, coalesce(pg_get_expr(i.indexprs, i.indrelid), ''), coalesce(pg_get_expr(i.indpred, i.indrelid), '') FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		WHERE i.indrelid = $1 AND NOT EXISTS (SELECT 1 FROM pg_constraint k WHERE k.conindid = i.indexrelid) ORDER BY c.relname`, oid)
	if err != nil {
		return TableReport{}, nil, err
	}
	var idx []def
	for irows.Next() {
		var d def
		if err := irows.Scan(&d.name, &d.sql, &d.index, &d.expr, &d.pred); err != nil {
			irows.Close()
			return TableReport{}, nil, err
		}
		idx = append(idx, d)
	}
	irows.Close()
	for _, d := range idx {
		m := indexRE.FindStringSubmatch(d.sql)
		if m == nil {
			notes = append(notes, "the index "+d.name+" has a definition that this restore does not rewrite and was not made again")
			continue
		}
		stmt := m[1] + pgx.Identifier{truncate63(to.Table + "_" + d.name)}.Sanitize() + m[3] + to.quoted() + m[5]
		if guarded {
			what, err := keep(classIndex, d.index, 0, []string{d.expr, d.pred})
			if err != nil {
				return TableReport{}, nil, fmt.Errorf("the index %s: %w", d.name, err)
			}
			if what != "" {
				rep.LeftOut = append(rep.LeftOut, fmt.Sprintf("the index %s of %s: %s. %s", d.name, to, because(what), addIt(to, owner, stmt)))
				continue
			}
		}
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return TableReport{}, nil, fmt.Errorf("the index %s: %w", d.name, err)
		}
		rep.Indexes++
	}
	if err := made(classIndex, "an index", `SELECT indexrelid FROM pg_catalog.pg_index WHERE indrelid = $1`); err != nil {
		return TableReport{}, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TableReport{}, nil, err
	}
	return rep, notes, nil
}

// checkRows compares the rows that the source has at the restore point with the rows that were loaded: a table with fewer or more rows than it had is never handed over
// as the restored table (design 15.4). It is its own function so that the rule has a test that does not need a failure of the copy.
func checkRows(from Object, source, loaded int64) error {
	if source != loaded {
		return fmt.Errorf("%s has %d rows at that point and %d were loaded", from, source, loaded)
	}
	return nil
}
