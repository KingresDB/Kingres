// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The source side of a cutover (design section 6). The task code asks a CutoverSource; the native PostgreSQL reader is one (below), the runner of the Debezium kinds is another.
// Everything a CutoverSource does on the source is a read, except the one logical message of the level of PostgreSQL (a message of the kind the mirror's own marks already
// are: the decision of the level, recorded in the design).

// The line of notCarried of a generated column, "<schema.table>: generated expression of column <name> (the target column is an ordinary column)". The runner writes the
// same text (CutoverCatalog, CutoverReads), and runnerGenerated reads it.
const (
	generatedLine    = ": generated expression of column "
	generatedLineEnd = " (the target column is an ordinary column)"
)

// runnerGenerated finds the generated and computed columns that the runner of a Debezium kind listed. The product does not show that the runner carries their values (the
// change tables of SQL Server hold NULL for a computed column), so the cutover asks for each by name; they stay in the comparison.
func runnerGenerated(lines []string) []cdccutover.PlanGenerated {
	var out []cdccutover.PlanGenerated
	for _, l := range lines {
		table, rest, ok := strings.Cut(l, generatedLine)
		column, ok2 := strings.CutSuffix(rest, generatedLineEnd)
		if ok && ok2 {
			out = append(out, cdccutover.PlanGenerated{Table: table, Column: column, Reason: "the reader of this kind of source is not shown to carry the values of a generated or computed column"})
		}
	}
	return out
}

// SourceSeq is a sequence of the source with the column that owns it.
type SourceSeq struct {
	cdccutover.SourceSequence
	// Table is the source table "schema.table" and Column the owning column; ColType is the target type text of the column.
	Table, Column, ColType string
}

// SourceCatalog is what a plan reads of the source's catalog (read-only).
type SourceCatalog struct {
	// Shapes are the mirrored tables by source name.
	Shapes    map[string]cdcnative.TableShape
	Sequences []SourceSeq
	FKs       []cdccutover.SourceFK
	// NotCarried lists, by name, the indexes, constraints and triggers of the mirrored tables that the cutover does not make.
	NotCarried []string
	// Generated are the generated columns whose values are not carried (or, for the kinds of the runner, not shown to be).
	Generated []cdccutover.PlanGenerated
	// Defaults are the columns of the mirrored tables that have a default on the source.
	Defaults []SourceColumnDefault
	// Bytes is the size of each mirrored table on the source (the downtime estimate of the plan).
	Bytes map[string]int64
}

// SourceColumnDefault is the default of one column: Table is the source table "schema.table" and Column the target column.
type SourceColumnDefault struct {
	Table, Column string
	Source        cdcmap.DefaultSource
	// UserObject says that the source knows the default to depend on an object of the user.
	UserObject bool
}

// CutoverSource is the source of the cutover.
type CutoverSource interface {
	Kind() cdcmap.Kind
	// Catalog reads the catalog of the mirrored tables.
	Catalog(ctx context.Context, recs []cdcstore.TableRecord) (SourceCatalog, error)
	// Level reads or writes the point P of the proof of the level once and returns it: the committed position of the mirror passes P when every transaction that committed on
	// the source before P is applied.
	Level(ctx context.Context, mirrorID int64, nonce string) (cce.Position, error)
	// Writers lists the sessions of the source that hold an open write transaction now (printed, never acted on).
	Writers(ctx context.Context) ([]string, error)
	// Digest reads the digest of a table's rows on the source at the level (counts: the rows only; keys: the key columns; checksums: every column).
	Digest(ctx context.Context, rec cdcstore.TableRecord, sh cdcnative.TableShape, level cdcmap.VerifyLevel) (cdcmap.TableDigest, error)
	Close()
}

// ---- PostgreSQL ----------------------------------------------------------------------------------------------------------------------------------------------------------

type pgCutoverSource struct {
	c *pgx.Conn
	// mirror is the id of the mirror, which names the publication
	mirror int64
}

func (p *pgCutoverSource) Kind() cdcmap.Kind { return cdcmap.Postgres }
func (p *pgCutoverSource) Close()            { _ = p.c.Close(context.Background()) }

func srcName(r cdcstore.TableRecord) string { return r.SourceSchema + "." + r.SourceTable }

// Level writes the marker of the level: it goes through the log behind every transaction that committed before it.
func (p *pgCutoverSource) Level(ctx context.Context, mirrorID int64, nonce string) (cce.Position, error) {
	lsn, err := cdcnative.SendLevel(ctx, cdcnative.PGEmitter{C: p.c}, mirrorID, nonce)
	if err != nil {
		return cce.Position{}, fmt.Errorf("the marker of the level could not be written at the source: %w", err)
	}
	return cce.PostgresPosition(lsn), nil
}

func (p *pgCutoverSource) Writers(ctx context.Context) ([]string, error) {
	rows, err := p.c.Query(ctx, `SELECT coalesce(usename, '') || ' (' || coalesce(application_name, '') || ')' FROM pg_stat_activity WHERE backend_xid IS NOT NULL AND pid <> pg_backend_pid() ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Catalog reads the sequences owned by a column of a mirrored table, the foreign keys among the mirrored tables and to others, the sizes, and the names of what is not carried.
func (p *pgCutoverSource) Catalog(ctx context.Context, recs []cdcstore.TableRecord) (SourceCatalog, error) {
	cat := SourceCatalog{Shapes: map[string]cdcnative.TableShape{}, Bytes: map[string]int64{}}
	mirrored := map[string]bool{}
	var num int
	if err := p.c.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&num); err != nil {
		return cat, err
	}
	published, err := intransfer.PublicationCarriesGenerated(ctx, p.c, num/10000, cdcnative.SlotName(p.mirror))
	if err != nil {
		return cat, err
	}
	for _, r := range recs {
		if r.State == "excluded" || r.State == "released" {
			continue
		}
		mirrored[srcName(r)] = true
		sh, err := cdcnative.ReadShape(ctx, p.c, r.SourceSchema, r.SourceTable)
		if err != nil {
			return cat, err
		}
		sh.MarkGenerated(published)
		cat.Shapes[srcName(r)] = sh
		for _, c := range sh.Columns {
			if !c.NotCarried {
				continue
			}
			why := "the publication of this mirror does not publish generated columns (the mirror was started by an older release)"
			switch {
			case c.Generated == 'v':
				why = "a virtual generated column is not published by PostgreSQL"
			case num/10000 < cdcnative.GeneratedPublishedMajor:
				why = fmt.Sprintf("PostgreSQL %d does not publish generated columns (%d and later do)", num/10000, cdcnative.GeneratedPublishedMajor)
			}
			cat.Generated = append(cat.Generated, cdccutover.PlanGenerated{Table: srcName(r), Column: c.Name, Reason: why})
		}
		defs, err := cdcnative.ReadDefaults(ctx, p.c, r.SourceSchema, r.SourceTable)
		if err != nil {
			return cat, err
		}
		for _, df := range defs {
			if df.Generated {
				cat.NotCarried = append(cat.NotCarried, srcName(r)+generatedLine+df.Column+generatedLineEnd)
				continue
			}
			cat.Defaults = append(cat.Defaults, SourceColumnDefault{Table: srcName(r), Column: df.Column, Source: cdcmap.DefaultSource{Expression: df.Expression}, UserObject: df.UserObject})
		}
		var n int64
		if err := p.c.QueryRow(ctx, `SELECT coalesce(pg_total_relation_size(to_regclass($1)), 0)`, pgx.Identifier{r.SourceSchema, r.SourceTable}.Sanitize()).Scan(&n); err != nil {
			return cat, err
		}
		cat.Bytes[srcName(r)] = n
	}
	// sequences owned by a column of a table of the mirror
	rows, err := p.c.Query(ctx, `SELECT sn.nspname || '.' || s.relname, tn.nspname || '.' || t.relname, a.attname, format_type(a.atttypid, a.atttypmod), sq.seqincrement, sq.seqcycle, pg_sequence_last_value(s.oid)
FROM pg_depend d
JOIN pg_class s ON s.oid = d.objid AND s.relkind = 'S'
JOIN pg_namespace sn ON sn.oid = s.relnamespace
JOIN pg_sequence sq ON sq.seqrelid = s.oid
JOIN pg_class t ON t.oid = d.refobjid
JOIN pg_namespace tn ON tn.oid = t.relnamespace
JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = d.refobjsubid
WHERE d.classid = 'pg_class'::regclass AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i') ORDER BY 1`)
	if err != nil {
		return cat, err
	}
	for rows.Next() {
		var sq SourceSeq
		var last *int64
		var inc int64
		if err := rows.Scan(&sq.Name, &sq.Table, &sq.Column, &sq.ColType, &inc, &sq.Cycle, &last); err != nil {
			rows.Close()
			return cat, err
		}
		if !mirrored[sq.Table] {
			continue
		}
		sq.Kind, sq.Value, sq.IsNext, sq.Increment, sq.UsedByMirroredColumn = cdcmap.Postgres, last, false, inc, true
		cat.Sequences = append(cat.Sequences, sq)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return cat, err
	}
	// the foreign keys of the mirrored tables (one row per column)
	frows, err := p.c.Query(ctx, `SELECT con.conname, cn.nspname || '.' || c.relname, a.attname, fn.nspname || '.' || fc.relname, fa.attname,
	CASE con.confdeltype WHEN 'a' THEN 'NO ACTION' WHEN 'r' THEN 'RESTRICT' WHEN 'c' THEN 'CASCADE' WHEN 'n' THEN 'SET NULL' WHEN 'd' THEN 'SET DEFAULT' END,
	CASE con.confupdtype WHEN 'a' THEN 'NO ACTION' WHEN 'r' THEN 'RESTRICT' WHEN 'c' THEN 'CASCADE' WHEN 'n' THEN 'SET NULL' WHEN 'd' THEN 'SET DEFAULT' END,
	con.convalidated
FROM pg_constraint con
JOIN pg_class c ON c.oid = con.conrelid JOIN pg_namespace cn ON cn.oid = c.relnamespace
JOIN pg_class fc ON fc.oid = con.confrelid JOIN pg_namespace fn ON fn.oid = fc.relnamespace
CROSS JOIN LATERAL unnest(con.conkey, con.confkey) WITH ORDINALITY AS k(attnum, fattnum, ord)
JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum
JOIN pg_attribute fa ON fa.attrelid = con.confrelid AND fa.attnum = k.fattnum
WHERE con.contype = 'f' ORDER BY cn.nspname, c.relname, con.conname, k.ord`)
	if err != nil {
		return cat, err
	}
	byKey := map[string]*cdccutover.SourceFK{}
	var order []string
	for frows.Next() {
		var name, tbl, col, rtbl, rcol, del, upd string
		var valid bool
		if err := frows.Scan(&name, &tbl, &col, &rtbl, &rcol, &del, &upd, &valid); err != nil {
			frows.Close()
			return cat, err
		}
		if !mirrored[tbl] {
			continue
		}
		k := tbl + "|" + name
		fk := byKey[k]
		if fk == nil {
			fk = &cdccutover.SourceFK{Name: name, Table: tbl, RefTable: rtbl, OnDelete: del, OnUpdate: upd, EnforcedBySource: valid}
			byKey[k] = fk
			order = append(order, k)
		}
		fk.Columns = append(fk.Columns, col)
		fk.RefColumns = append(fk.RefColumns, rcol)
	}
	frows.Close()
	if err := frows.Err(); err != nil {
		return cat, err
	}
	for _, k := range order {
		cat.FKs = append(cat.FKs, *byKey[k])
	}
	// what the cutover does not make: the indexes that are not the primary key, the unique, check and exclusion constraints, the triggers of the user
	var names []string
	for n := range mirrored {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		nrows, err := p.c.Query(ctx, `SELECT 'index ' || ic.relname FROM pg_index i JOIN pg_class ic ON ic.oid = i.indexrelid WHERE i.indrelid = to_regclass($1) AND NOT i.indisprimary
UNION ALL SELECT 'constraint ' || conname FROM pg_constraint WHERE conrelid = to_regclass($1) AND contype IN ('u', 'c', 'x')
UNION ALL SELECT 'trigger ' || tgname FROM pg_trigger WHERE tgrelid = to_regclass($1) AND NOT tgisinternal
UNION ALL SELECT 'row level security policy ' || polname FROM pg_policy WHERE polrelid = to_regclass($1)
UNION ALL SELECT CASE WHEN d.objsubid = 0 THEN 'comment on the table' ELSE 'comment on column ' || a.attname END FROM pg_description d LEFT JOIN pg_attribute a ON a.attrelid = d.objoid AND a.attnum = d.objsubid WHERE d.classoid = 'pg_class'::regclass AND d.objoid = to_regclass($1)
UNION ALL SELECT 'collation of column ' || a.attname FROM pg_attribute a JOIN pg_type t ON t.oid = a.atttypid WHERE a.attrelid = to_regclass($1) AND a.attnum > 0 AND NOT a.attisdropped AND a.attcollation <> t.typcollation
ORDER BY 1`, quoteQualified(n))
		if err != nil {
			return cat, err
		}
		for nrows.Next() {
			var s string
			if err := nrows.Scan(&s); err != nil {
				nrows.Close()
				return cat, err
			}
			cat.NotCarried = append(cat.NotCarried, n+": "+s)
		}
		nrows.Close()
		if err := nrows.Err(); err != nil {
			return cat, err
		}
	}
	return cat, nil
}

func quoteQualified(dotted string) string {
	i := strings.Index(dotted, ".")
	return pgx.Identifier{dotted[:i], dotted[i+1:]}.Sanitize()
}

// digestSettings are the session settings of the two sides of a digest: the same text form of every value, so that equal values give equal text.
var digestSettings = []string{
	"SET LOCAL search_path = pg_catalog", "SET LOCAL TimeZone = 'UTC'", "SET LOCAL DateStyle = 'ISO'", "SET LOCAL extra_float_digits = 3", "SET LOCAL bytea_output = 'hex'",
	"SET LOCAL IntervalStyle = 'iso_8601'", "SET LOCAL statement_timeout = '30min'",
}

// digestColumns are the columns a level reads: none for counts, the key for keys (every column when the table has no key), every column for checksums.
func digestColumns(level cdcmap.VerifyLevel, sh cdcnative.TableShape) []string {
	switch level {
	case cdcmap.LevelCounts:
		return nil
	case cdcmap.LevelKeys:
		if len(sh.Key) > 0 {
			return sh.Key
		}
	}
	cols := make([]string, 0, len(sh.Columns))
	for _, c := range sh.Columns {
		if !c.NotCarried {
			cols = append(cols, c.Name)
		}
	}
	return cols
}

// DigestSQL is the statement that gives (rows, sum of the row digests modulo 2^64, xor of them) of a table; the same text is run on both sides. The text of a row is, per column in
// the order given, the mark N for NULL or V, the length and the text of the value, so that no value can be mistaken for another; the digest of a row is the first 8 bytes of the
// MD5 of that text (the pure Go form of the same digest is cdcmap.RowDigest, used where the rows cross the socket).
func DigestSQL(schema, table string, cols []string) (string, error) {
	q, err := sqlx.QualifiedIdent(schema, table)
	if err != nil {
		return "", err
	}
	if len(cols) == 0 {
		return `SELECT pg_catalog.count(*)::pg_catalog.text, '0', '0' FROM ` + q.String(), nil
	}
	parts := make([]string, len(cols))
	for i, c := range cols {
		id, err := sqlx.NewIdent(c)
		if err != nil {
			return "", err
		}
		parts[i] = fmt.Sprintf(`CASE WHEN %[1]s IS NULL THEN 'N;' ELSE 'V' || pg_catalog.length(%[1]s::pg_catalog.text) || ':' || %[1]s::pg_catalog.text END`, id.String())
	}
	const two64 = "18446744073709551616::pg_catalog.numeric"
	return `SELECT pg_catalog.count(*)::pg_catalog.text,
	coalesce(pg_catalog.mod(pg_catalog.sum(h::pg_catalog.numeric + CASE WHEN h < 0 THEN ` + two64 + ` ELSE 0::pg_catalog.numeric END), ` + two64 + `), 0)::pg_catalog.text,
	coalesce(pg_catalog.bit_xor(h), 0)::pg_catalog.text
FROM (SELECT ('x' || pg_catalog.substr(pg_catalog.md5(pg_catalog.concat(` + strings.Join(parts, ", ") + `)), 1, 16))::pg_catalog.bit(64)::pg_catalog.int8 AS h FROM ` + q.String() + `) s`, nil
}

// ParseDigest turns the three texts of DigestSQL into a TableDigest.
func ParseDigest(rows, sum, xor string) (cdcmap.TableDigest, error) {
	var d cdcmap.TableDigest
	if _, err := fmt.Sscanf(rows, "%d", &d.Rows); err != nil {
		return d, err
	}
	if _, err := fmt.Sscanf(sum, "%d", &d.Sum); err != nil {
		return d, err
	}
	var x int64
	if _, err := fmt.Sscanf(xor, "%d", &x); err != nil {
		return d, err
	}
	d.Xor = uint64(x)
	return d, nil
}

// RunDigest runs DigestSQL for a table in one read-only transaction of the connection with the settings above.
func RunDigest(ctx context.Context, c *pgx.Conn, iso pgx.TxIsoLevel, schema, table string, cols []string, role string) (cdcmap.TableDigest, error) {
	sql, err := DigestSQL(schema, table, cols)
	if err != nil {
		return cdcmap.TableDigest{}, err
	}
	tx, err := c.BeginTx(ctx, pgx.TxOptions{IsoLevel: iso, AccessMode: pgx.ReadOnly})
	if err != nil {
		return cdcmap.TableDigest{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, s := range digestSettings {
		if _, err := tx.Exec(ctx, s); err != nil {
			return cdcmap.TableDigest{}, err
		}
	}
	if role != "" {
		id, err := sqlx.NewIdent(role)
		if err != nil {
			return cdcmap.TableDigest{}, err
		}
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+id.String()); err != nil {
			return cdcmap.TableDigest{}, err
		}
	}
	var a, b, x string
	if err := tx.QueryRow(ctx, sql).Scan(&a, &b, &x); err != nil {
		return cdcmap.TableDigest{}, err
	}
	return ParseDigest(a, b, x)
}

// Digest reads the table on the source in a repeatable-read read-only transaction.
func (p *pgCutoverSource) Digest(ctx context.Context, rec cdcstore.TableRecord, sh cdcnative.TableShape, level cdcmap.VerifyLevel) (cdcmap.TableDigest, error) {
	return RunDigest(ctx, p.c, pgx.RepeatableRead, rec.SourceSchema, rec.SourceTable, digestColumns(level, sh), "")
}
