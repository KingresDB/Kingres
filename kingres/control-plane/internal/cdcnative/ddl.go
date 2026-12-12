// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// TableShape is a source table as the generator needs it: the columns with their type text and nullability, and the primary key.
type TableShape struct {
	Columns []ShapeColumn
	Key     []string
}

// ShapeColumn is one column.
type ShapeColumn struct {
	Name, Type string
	NotNull    bool
}

// ReadShape reads the shape of a source table from its catalog (the query session of the source). Defaults, identity, generated expressions, collations and constraints other than the
// primary key are not carried: the target holds the data the stream brings, it does not compute anything (design section 6, step 3).
func ReadShape(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, schema, table string) (TableShape, error) {
	var sh TableShape
	rows, err := q.Query(ctx, `SELECT a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull
FROM pg_attribute a WHERE a.attrelid = to_regclass($1) AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum`, pgx.Identifier{schema, table}.Sanitize())
	if err != nil {
		return sh, err
	}
	for rows.Next() {
		var c ShapeColumn
		if err := rows.Scan(&c.Name, &c.Type, &c.NotNull); err != nil {
			rows.Close()
			return sh, err
		}
		sh.Columns = append(sh.Columns, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return sh, err
	}
	if len(sh.Columns) == 0 {
		return sh, fmt.Errorf("cdcnative: the table %s.%s has no columns or does not exist on the source", schema, table)
	}
	krows, err := q.Query(ctx, `SELECT a.attname FROM pg_index i JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord) ON true
JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum WHERE i.indrelid = to_regclass($1) AND i.indisprimary ORDER BY k.ord`, pgx.Identifier{schema, table}.Sanitize())
	if err != nil {
		return sh, err
	}
	defer krows.Close()
	for krows.Next() {
		var n string
		if err := krows.Scan(&n); err != nil {
			return sh, err
		}
		sh.Key = append(sh.Key, n)
	}
	return sh, krows.Err()
}

// CreateTableSQL is the statement that makes the target table (never an existing one: no IF NOT EXISTS, so a name that is taken is an error the caller turns into
// name_collision). A table with no key is made keyless only when insertOnly says it is append-only; otherwise the caller must have refused it before.
func CreateTableSQL(schema, table string, sh TableShape, insertOnly bool) (string, error) {
	q, err := sqlx.QualifiedIdent(schema, table)
	if err != nil {
		return "", err
	}
	if len(sh.Key) == 0 && !insertOnly {
		return "", fmt.Errorf("cdcnative: %s.%s has no primary key and is not append-only", schema, table)
	}
	var cols []string
	for _, c := range sh.Columns {
		id, err := sqlx.NewIdent(c.Name)
		if err != nil {
			return "", err
		}
		if !safeType(c.Type) {
			return "", fmt.Errorf("cdcnative: the type %q of column %s is not made by the generator", c.Type, c.Name)
		}
		s := id.String() + " " + c.Type
		if c.NotNull {
			s += " NOT NULL"
		}
		cols = append(cols, s)
	}
	if len(sh.Key) > 0 {
		var ks []string
		for _, k := range sh.Key {
			id, err := sqlx.NewIdent(k)
			if err != nil {
				return "", err
			}
			ks = append(ks, id.String())
		}
		cols = append(cols, "PRIMARY KEY ("+strings.Join(ks, ", ")+")")
	}
	return "CREATE TABLE " + q.String() + " (" + strings.Join(cols, ", ") + ")", nil
}

// safeType admits the text that format_type gives for built-in types and arrays of them; a quoted or schema-qualified name (a user-defined type) is not made here (the
// preflight refuses such a table with a named blocker before this is reached).
func safeType(t string) bool {
	for _, r := range t {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == ' ', r == '(', r == ')', r == ',', r == '[', r == ']':
		default:
			return false
		}
	}
	return t != ""
}
