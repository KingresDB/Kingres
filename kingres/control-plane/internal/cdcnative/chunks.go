// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// SessionSettings are the settings under which the text of a value is written on the source: the same as the stream's (rule R17), so a chunk's text is the text that the
// stream would carry for the same value.
var SessionSettings = []string{"SET TimeZone = 'UTC'", "SET DateStyle = 'ISO'", "SET extra_float_digits = 3", "SET bytea_output = 'hex'"}

// PrepareSession sets a read-only session of the source for the chunk reads: the settings of the stream, no write, a bounded statement, a name that says what it is.
func PrepareSession(ctx context.Context, c *pgx.Conn) error {
	if err := intransfer.ReadOnlySession(ctx, c); err != nil {
		return err
	}
	if _, err := c.Exec(ctx, "SET application_name = 'kingres-cdc'"); err != nil {
		return err
	}
	for _, s := range SessionSettings {
		if _, err := c.Exec(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// PGChunks reads chunks of the tables of a PostgreSQL source (ChunkSource) from the facts that the facts reader made and a session that PrepareSession set up.
type PGChunks struct {
	C     *pgx.Conn
	Facts intransfer.SourceFacts
}

type tableQ struct {
	qual  string
	cols  string   // "a"::text, ... in the order of the structure
	key   []string // quoted key columns in key order
	types []string // the types of the key columns
	st    *cce.Structure
}

func (p *PGChunks) table(name string) (*tableQ, error) {
	tf, ok := p.Facts.Table(name)
	if !ok {
		return nil, fmt.Errorf("cdcnative: %s is not in the facts of the source", name)
	}
	if tf.Structure == nil {
		return nil, fmt.Errorf("cdcnative: %s has no structure", name)
	}
	q := &tableQ{st: tf.Structure}
	var err error
	if q.qual, err = qualified(tf.Schema, tf.Name); err != nil {
		return nil, err
	}
	typeOf := map[string]string{}
	for _, c := range tf.Columns {
		typeOf[c.Name] = c.Type
	}
	var cols []string
	for _, c := range tf.Structure.Columns {
		id, err := sqlx.NewIdent(c.Name)
		if err != nil {
			return nil, err
		}
		cols = append(cols, "t."+id.String()+"::text")
	}
	q.cols = strings.Join(cols, ", ")
	for _, i := range tf.Structure.Key() {
		c := tf.Structure.Columns[i]
		id, err := sqlx.NewIdent(c.Name)
		if err != nil {
			return nil, err
		}
		q.key = append(q.key, "t."+id.String())
		q.types = append(q.types, typeOf[c.Name])
	}
	if len(q.key) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNoKey, name)
	}
	return q, nil
}

func qualified(schema, name string) (string, error) {
	s, err := sqlx.NewIdent(schema)
	if err != nil {
		return "", err
	}
	n, err := sqlx.NewIdent(name)
	if err != nil {
		return "", err
	}
	return s.String() + "." + n.String(), nil
}

// Structure implements ChunkSource.
func (p *PGChunks) Structure(table string) (*cce.Structure, error) {
	q, err := p.table(table)
	if err != nil {
		return nil, err
	}
	return q.st, nil
}

func scanRows(rows pgx.Rows, n int) ([]cce.Row, error) {
	defer rows.Close()
	var out []cce.Row
	for rows.Next() {
		vals := make([]*string, n)
		dest := make([]any, n)
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		r := make(cce.Row, n)
		for i, v := range vals {
			if v == nil {
				r[i] = cce.N
			} else {
				r[i] = cce.T(*v)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReadChunk implements ChunkSource: one statement, so the rows are one snapshot of the source taken after the low mark was written.
func (p *PGChunks) ReadChunk(ctx context.Context, table string, after []string, limit int) (Chunk, error) {
	q, err := p.table(table)
	if err != nil {
		return Chunk{}, err
	}
	sql := "SELECT " + q.cols + " FROM " + q.qual + " AS t"
	var args []any
	if len(after) > 0 {
		if len(after) != len(q.key) {
			return Chunk{}, fmt.Errorf("cdcnative: the cursor of %s has %d parts, the key has %d", table, len(after), len(q.key))
		}
		var ph []string
		for i, a := range after {
			args = append(args, a)
			ph = append(ph, fmt.Sprintf("$%d::%s", i+1, q.types[i]))
		}
		sql += " WHERE (" + strings.Join(q.key, ", ") + ") > (" + strings.Join(ph, ", ") + ")"
	}
	sql += " ORDER BY " + strings.Join(q.key, ", ") + fmt.Sprintf(" LIMIT %d", limit)
	rs, err := p.C.Query(ctx, sql, args...)
	if err != nil {
		return Chunk{}, err
	}
	rows, err := scanRows(rs, len(q.st.Columns))
	if err != nil {
		return Chunk{}, err
	}
	ch := Chunk{Rows: rows, Last: len(rows) < limit}
	if len(rows) > 0 {
		ch.LastKey = keyParts(q.st, rows[len(rows)-1])
	}
	return ch, nil
}

// ReadRows implements ChunkSource.
func (p *PGChunks) ReadRows(ctx context.Context, table string, keys [][]string) ([]cce.Row, error) {
	q, err := p.table(table)
	if err != nil {
		return nil, err
	}
	var out []cce.Row
	for _, k := range keys {
		if len(k) != len(q.key) {
			return nil, fmt.Errorf("cdcnative: a key of %s has %d parts, the key has %d", table, len(k), len(q.key))
		}
		var conds []string
		var args []any
		for i, v := range k {
			args = append(args, v)
			conds = append(conds, fmt.Sprintf("%s = $%d::%s", q.key[i], i+1, q.types[i]))
		}
		rs, err := p.C.Query(ctx, "SELECT "+q.cols+" FROM "+q.qual+" AS t WHERE "+strings.Join(conds, " AND "), args...)
		if err != nil {
			return nil, err
		}
		rows, err := scanRows(rs, len(q.st.Columns))
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

// EmitMessageSQL is the statement that writes one non-transactional message, for the server_version the source reported. The form with the flush argument exists from PostgreSQL 17;
// 15 and 16 have the three-argument form (a text and a bytea overload, hence the casts), whose message is flushed with the next flush of the log. A version that cannot be read gets
// the three-argument form, which every supported major (15 to 19) accepts.
func EmitMessageSQL(serverVersion string) string {
	if major, ok := serverMajor(serverVersion); ok && major >= 17 {
		return "SELECT pg_catalog.pg_logical_emit_message(false, $1::text, $2::text, true)::text"
	}
	return "SELECT pg_catalog.pg_logical_emit_message(false, $1::text, $2::text)::text"
}

// serverMajor reads the major of a server_version such as "16.15", "17devel" or "15beta1".
func serverMajor(v string) (int, bool) {
	n, digits := 0, 0
	for _, c := range v {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
		digits++
	}
	return n, digits > 0
}

// PGEmitter writes the marks as non-transactional logical messages (design section 7: `pg_logical_emit_message(false, 'kingres-cdc', <json>, true)`), on a session
// of its own that is not read only for this one function (the function writes WAL, never a table). The role needs EXECUTE on it (trial X8).
type PGEmitter struct{ C *pgx.Conn }

// Emit implements Emitter.
func (e PGEmitter) Emit(ctx context.Context, m Mark) (uint64, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return 0, err
	}
	var lsn string
	if err := e.C.QueryRow(ctx, EmitMessageSQL(e.C.PgConn().ParameterStatus("server_version")), Prefix, string(b)).Scan(&lsn); err != nil {
		return 0, err
	}
	var hi, lo uint32
	if _, err := fmt.Sscanf(lsn, "%X/%X", &hi, &lo); err != nil {
		return 0, fmt.Errorf("cdcnative: not an LSN: %q", lsn)
	}
	return uint64(hi)<<32 | uint64(lo), nil
}
