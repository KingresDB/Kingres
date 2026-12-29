// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcrun"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The source side of the cutover for the Debezium kinds (design section 6). Every read of the source is a read-only question to an observer session of the runner (catalog,
// writers, the head, the rows of the verification); the proof of the level is the Level frame on the live streaming session of the mirror, which the supervisor keeps
// (cdcrun.Debezium.Session).

// CaptureInterval is the polling or commit interval of a kind's capture that the quiet window must be at least twice (design section 6 (b), part 3). They are the defaults
// of the databases (SQL Server's capture job polls every 5 s, Db2's ASN capture commits every 30 s): a source that has set another interval is a trial finding (X15), the
// window then is the setting cdc.cutover.quietSeconds when that is longer.
func CaptureInterval(k cdcmap.Kind) time.Duration {
	switch k {
	case cdcmap.SQLServer:
		return 5 * time.Second
	case cdcmap.DB2:
		return 30 * time.Second
	}
	return 0
}

// colMap is the mapping of one column of a mirrored table.
type colMap struct {
	m        cdcmap.Mapping
	nullable bool
}

type dbzCutSource struct {
	d       *Driver
	m       cdcstore.Mirror
	s       cdcstore.Source
	kind    cdcmap.Kind
	maps    map[string]map[string]colMap // source table -> column -> mapping
	srcCols map[string]map[string]string // source table -> target column name -> the column name at the source

	mu     sync.Mutex
	notOne bool // a verification read of this source was not one snapshot (review M10)
}

var _ CutoverSource = (*dbzCutSource)(nil)

func (d *Driver) dbzCutSource(m cdcstore.Mirror, s cdcstore.Source) (CutoverSource, error) {
	if d.Observer == nil || d.Dbz == nil {
		return nil, problem.New(problem.RunnerUnavailable, "The runner of the "+s.Kind+" kind is not wired into this server.")
	}
	return &dbzCutSource{d: d, m: m, s: s, kind: cdcmap.Kind(s.Kind), maps: map[string]map[string]colMap{}}, nil
}

func (c *dbzCutSource) Kind() cdcmap.Kind { return c.kind }
func (c *dbzCutSource) Close()            {}

// ByQuietWindow says that the kind's runner cannot prove the level (Db2, decision P25-17): the quiet window is the proof, the request names level_by_quiet_window and the
// verification is checksums.
func (c *dbzCutSource) ByQuietWindow() bool { return c.kind == cdcmap.DB2 }

func tableNames(recs []cdcstore.TableRecord) []string {
	var out []string
	for _, t := range tableSources(recs) {
		out = append(out, t[0]+"."+t[1])
	}
	return out
}

func optInt(s *string) (*int64, error) {
	if s == nil {
		return nil, nil
	}
	v, err := strconv.ParseInt(*s, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("a sequence value is not a number")
	}
	return &v, nil
}

// mirrorTables are the source tables of the mirror: an observer session of the runner is opened with the table list of the mirror (its properties need one), also for the
// reads that name no table.
func (c *dbzCutSource) mirrorTables(ctx context.Context) []string {
	recs, err := c.d.Run.ListTables(ctx, c.m.ID)
	if err != nil {
		return nil
	}
	return tableNames(recs)
}

// Catalog asks the observer for the catalog and the structures of the mirrored tables.
func (c *dbzCutSource) Catalog(ctx context.Context, recs []cdcstore.TableRecord) (SourceCatalog, error) {
	cat := SourceCatalog{Shapes: map[string]cdcnative.TableShape{}, Bytes: map[string]int64{}}
	names := tableNames(recs)
	res, err := c.d.Observer.Observe(ctx, c.m, c.s, names, []string{cdcframe.ObserveCatalog, cdcframe.ObserveStructure})
	if err != nil {
		return cat, fmt.Errorf("the observer of the source: %w", err)
	}
	if res.Catalog == nil {
		return cat, problem.New(problem.RunnerUnavailable, "The runner of the change data capture package does not answer the catalog request; the package is older than this server.")
	}
	colTypes := map[string]map[string]string{}
	for _, st := range res.Structures {
		st, ferr := cce.FoldColumnNames(cce.Kind(c.kind), c.m.NameCase, st)
		if ferr != nil {
			return cat, problem.New(problem.Conflict, ferr.Error())
		}
		sh, maps, refusals := shapeOf(c.kind, st)
		if len(refusals) > 0 {
			return cat, problem.New(problem.Conflict, "The table "+st.Table.String()+" has columns that cannot be carried: "+fmt.Sprint(refusals))
		}
		n := st.Table.String()
		cat.Shapes[n] = sh
		cm := map[string]colMap{}
		ct := map[string]string{}
		for i, col := range st.Columns {
			cm[col.Name] = colMap{maps[i], col.Nullable}
			ct[col.Name] = sh.Columns[i].Type
			c.srcName(n, col.Name, col.Source())
		}
		c.maps[n] = cm
		colTypes[n] = ct
	}
	for n, b := range res.Catalog.Sizes {
		cat.Bytes[n] = b
	}
	cat.NotCarried = append(cat.NotCarried, res.Catalog.NotCarried...)
	for _, g := range runnerGenerated(res.Catalog.NotCarried) {
		g.Column = cce.TargetColumnName(cce.Kind(c.kind), c.m.NameCase, g.Column)
		cat.Generated = append(cat.Generated, g)
	}
	cat.NotCarried = append(cat.NotCarried, "comments and column collations of the source are not carried")
	if res.Catalog.Defaults == nil {
		cat.NotCarried = append(cat.NotCarried, "column defaults: the runner did not report them (a runner of an older release); compare them by hand")
	}
	for _, df := range res.Catalog.Defaults {
		cat.Defaults = append(cat.Defaults, SourceColumnDefault{Table: df.Table, Column: cce.TargetColumnName(cce.Kind(c.kind), c.m.NameCase, df.Column),
			Source: cdcmap.DefaultSource{Expression: df.Expression, Literal: df.Literal}})
	}
	for _, q := range res.Catalog.Sequences {
		last, err := optInt(q.LastValue)
		if err != nil {
			return cat, err
		}
		next, err := optInt(q.NextValue)
		if err != nil {
			return cat, err
		}
		qcol := cce.TargetColumnName(cce.Kind(c.kind), c.m.NameCase, q.Column)
		sq := SourceSeq{Table: q.Table, Column: qcol, ColType: colTypes[q.Table][qcol]}
		sq.Kind, sq.Name, sq.Increment, sq.Cycle, sq.UsedByMirroredColumn = c.kind, q.Name, q.Increment, q.Cycle, true
		if next != nil {
			sq.Value, sq.IsNext = next, true
		} else {
			sq.Value = last
		}
		cat.Sequences = append(cat.Sequences, sq)
	}
	for _, f := range res.Catalog.ForeignKeys {
		cat.FKs = append(cat.FKs, cdccutover.SourceFK{Name: f.Name, Table: f.Table, Columns: c.targetCols(f.Columns), RefTable: f.RefTable, RefColumns: c.targetCols(f.RefColumns), OnDelete: f.OnDelete, OnUpdate: f.OnUpdate, EnforcedBySource: f.Enforced})
	}
	return cat, nil
}

// Level reads the source's head through an observer session, asks the live session to say when its reading has passed it (and the applier has committed everything the
// runner sent before), and returns the position at which the stream stands then: the order of the last item delivered, so the committed position passes it as soon as the
// applier has acknowledged it, and an item above it is a transaction that came after the level. A kind that cannot prove the level (Db2) sends no frame: the quiet window is
// the proof.
func (c *dbzCutSource) Level(ctx context.Context, mirrorID int64, nonce string) (cce.Position, error) {
	sess := c.d.Dbz.Session(mirrorID)
	if sess == nil {
		return cce.Position{}, problem.New(problem.CutoverNotLevel, "level_late: the runner of the mirror is not connected to this server.")
	}
	if c.ByQuietWindow() {
		return cce.Position{Kind: sess.Kind(), Order: sess.LastOrder()}, nil
	}
	res, err := c.d.Observer.Observe(ctx, c.m, c.s, c.mirrorTables(ctx), []string{cdcframe.ObserveHead})
	if err != nil {
		return cce.Position{}, fmt.Errorf("the head of the source: %w", err)
	}
	if res.Head == nil {
		return cce.Position{}, errors.New("the runner did not say the head of the source")
	}
	wait := 10 * time.Minute
	if c.d.Settings != nil {
		if s, err := c.d.Settings(ctx); err == nil {
			if w := time.Duration(s.Int("cutoverWaitMinutes")) * time.Minute; w > 0 {
				wait = w
			}
		}
	}
	if _, err := sess.Level(ctx, nonce, res.Head.Text, wait); err != nil {
		if errors.Is(err, cdcrun.ErrLevelUnprovable) {
			return cce.Position{}, problem.New(problem.CutoverNotLevel, "level_unprovable: "+err.Error())
		}
		return cce.Position{}, problem.New(problem.CutoverNotLevel, "level_late: the stream did not reach the head of the source: "+err.Error())
	}
	// the answer of the runner is not proof that every transaction up to the head was written to the client yet (review H1): the point the target must reach is the head
	// itself, as an order (binary log coordinates) or as a GTID set, and not only the last item that was handed to the applier
	pos := cce.Position{Kind: sess.Kind(), Order: sess.LastOrder()}
	if o, ok := binlogOrder(res.Head.Text); ok {
		if bytes.Compare(o, pos.Order) > 0 {
			pos.Order = o
		}
	} else if pos.Kind == cce.KindMySQL || pos.Kind == cce.KindMariaDB {
		pos.GTID = res.Head.Text
	}
	return pos, nil
}

var binlogText = regexp.MustCompile(`^.+\.(\d+):(\d+)$`)

// binlogOrder reads the head of a MySQL without GTID ("mysql-bin.000003:210547") as the order the stream gives its positions (file number, offset).
func binlogOrder(text string) ([]byte, bool) {
	m := binlogText.FindStringSubmatch(text)
	if m == nil {
		return nil, false
	}
	n, err1 := strconv.ParseUint(m[1], 10, 32)
	p, err2 := strconv.ParseUint(m[2], 10, 63)
	if err1 != nil || err2 != nil {
		return nil, false
	}
	b := make([]byte, 12)
	binary.BigEndian.PutUint32(b, uint32(n))
	binary.BigEndian.PutUint64(b[4:], p)
	return b, true
}

func (c *dbzCutSource) Writers(ctx context.Context) ([]string, error) {
	res, err := c.d.Observer.Observe(ctx, c.m, c.s, c.mirrorTables(ctx), []string{cdcframe.ObserveWriters})
	if err != nil {
		return nil, err
	}
	if res.Writers == nil {
		return nil, nil
	}
	return res.Writers.Sessions, nil
}

// columnMaps returns the mappings of a table, reading the structures when the plan did not (the verification runs in a task of its own).
func (c *dbzCutSource) columnMaps(ctx context.Context, name string) (map[string]colMap, error) {
	if m, ok := c.maps[name]; ok {
		return m, nil
	}
	res, err := c.d.Observer.Observe(ctx, c.m, c.s, []string{name}, []string{cdcframe.ObserveStructure})
	if err != nil {
		return nil, err
	}
	for _, st := range res.Structures {
		st, ferr := cce.FoldColumnNames(cce.Kind(c.kind), c.m.NameCase, st)
		if ferr != nil {
			return nil, ferr
		}
		_, maps, _ := shapeOf(c.kind, st)
		cm := map[string]colMap{}
		for i, col := range st.Columns {
			cm[col.Name] = colMap{maps[i], col.Nullable}
			c.srcName(st.Table.String(), col.Name, col.Source())
		}
		c.maps[st.Table.String()] = cm
	}
	m, ok := c.maps[name]
	if !ok {
		return nil, fmt.Errorf("the source does not show the table %s", name)
	}
	return m, nil
}

// canonMapped turns the canonical text of a source value into the text that is hashed: the mapping's forward function, then the canonical form of the target's family.
func (cm colMap) canonMapped(v *string) (*string, error) {
	out, err := cm.m.Convert(v, cm.nullable)
	if err != nil || out == nil {
		return out, err
	}
	s, err := cdcmap.Canon(cm.m.Family, *out, cm.m.FloatBits)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// Digest reads the table on the source: the count made by the source, and for keys and checksums the rows, in the canonical text, hashed here after the mapper's forward
// function.
func (c *dbzCutSource) Digest(ctx context.Context, rec cdcstore.TableRecord, sh cdcnative.TableShape, level cdcmap.VerifyLevel) (cdcmap.TableDigest, error) {
	name := srcName(rec)
	cols := digestColumns(level, sh)
	maps, err := c.columnMaps(ctx, name)
	if err != nil {
		return cdcmap.TableDigest{}, err
	}
	spec := cdcframe.VerifySpec{Table: name, Columns: c.sourceCols(name, cols), Level: string(level)}
	var dg cdcmap.TableDigest
	onRows := func(r *cdcframe.Rows) error {
		for _, row := range r.Rows {
			if len(row) != len(cols) {
				return fmt.Errorf("a row of %s has %d values, %d columns were asked", name, len(row), len(cols))
			}
			vals := make([]*string, len(cols))
			for i, v := range row {
				x, err := maps[cols[i]].canonMapped(v)
				if err != nil {
					return fmt.Errorf("column %s of %s: %w", cols[i], name, err)
				}
				vals[i] = x
			}
			dg.AddValues(vals)
		}
		return nil
	}
	res, err := c.d.Observer.ObserveVerify(ctx, c.m, c.s, spec, onRows)
	if err != nil {
		return dg, err
	}
	if res.Count == nil {
		return dg, errors.New("the runner did not count the table")
	}
	if !res.Count.OneSnapshot {
		// the count and the rows were separate statements (SQL Server without snapshot isolation, Db2): the result proves nothing without a proved quiet window (review M10)
		c.mu.Lock()
		c.notOne = true
		c.mu.Unlock()
	}
	if level == cdcmap.LevelCounts {
		return cdcmap.TableDigest{Rows: uint64(res.Count.Rows)}, nil
	}
	if int64(dg.Rows) != res.Count.Rows {
		return dg, fmt.Errorf("the source counted %d rows of %s and sent %d: the read was not consistent", res.Count.Rows, name, dg.Rows)
	}
	return dg, nil
}

// TargetDigest reads the target side in the same canonical form (design section 6, "One canonical form for both engines"): the columns as text under the fixed formats,
// turned into the canonical text of their family, hashed here.
func (c *dbzCutSource) TargetDigest(ctx context.Context, tc *pgx.Conn, rec cdcstore.TableRecord, sh cdcnative.TableShape, level cdcmap.VerifyLevel) (cdcmap.TableDigest, error) {
	cols := digestColumns(level, sh)
	if len(cols) == 0 {
		return RunDigest(ctx, tc, pgx.RepeatableRead, rec.TargetSchema, rec.TargetTable, nil, "")
	}
	maps, err := c.columnMaps(ctx, srcName(rec))
	if err != nil {
		return cdcmap.TableDigest{}, err
	}
	q, err := sqlx.QualifiedIdent(rec.TargetSchema, rec.TargetTable)
	if err != nil {
		return cdcmap.TableDigest{}, err
	}
	sel := ""
	for i, col := range cols {
		id, err := sqlx.NewIdent(col)
		if err != nil {
			return cdcmap.TableDigest{}, err
		}
		if i > 0 {
			sel += ", "
		}
		sel += id.String() + "::pg_catalog.text"
	}
	tx, err := tc.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return cdcmap.TableDigest{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, s := range digestSettings {
		if _, err := tx.Exec(ctx, s); err != nil {
			return cdcmap.TableDigest{}, err
		}
	}
	rows, err := tx.Query(ctx, "SELECT "+sel+" FROM "+q.String())
	if err != nil {
		return cdcmap.TableDigest{}, err
	}
	defer rows.Close()
	var dg cdcmap.TableDigest
	vals := make([]*string, len(cols))
	dest := make([]any, len(cols))
	for i := range dest {
		dest[i] = &vals[i]
	}
	for rows.Next() {
		for i := range vals {
			vals[i] = nil
		}
		if err := rows.Scan(dest...); err != nil {
			return dg, err
		}
		out := make([]*string, len(cols))
		for i, v := range vals {
			if v == nil {
				continue
			}
			s, err := cdcmap.Canon(maps[cols[i]].m.Family, *v, maps[cols[i]].m.FloatBits)
			if err != nil {
				return dg, fmt.Errorf("column %s of %s on the target: %w", cols[i], rec.TargetTable, err)
			}
			out[i] = &s
		}
		dg.AddValues(out)
	}
	return dg, rows.Err()
}

// TargetDigester is implemented by a source whose digest is not the SQL of RunDigest on both sides (the Debezium kinds hash the canonical text in Go).
type TargetDigester interface {
	TargetDigest(ctx context.Context, tc *pgx.Conn, rec cdcstore.TableRecord, sh cdcnative.TableShape, level cdcmap.VerifyLevel) (cdcmap.TableDigest, error)
}

// SnapshotSource is implemented by a source that knows whether every verification read it made was one snapshot of the source (the count frame field oneSnapshot).
type SnapshotSource interface{ ReadNotOneSnapshot() bool }

// ReadNotOneSnapshot says that at least one read of the verification was not one snapshot.
func (c *dbzCutSource) ReadNotOneSnapshot() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.notOne
}

// QuietWindowSource is implemented by a source that cannot prove the level (decision P25-17).
type QuietWindowSource interface{ ByQuietWindow() bool }

// srcName remembers the name that a column has at the source (the verification reads the source by it) when the target name is another (Oracle and Db2 upper case names).
func (c *dbzCutSource) srcName(table, target, source string) {
	if target == source {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.srcCols == nil {
		c.srcCols = map[string]map[string]string{}
	}
	if c.srcCols[table] == nil {
		c.srcCols[table] = map[string]string{}
	}
	c.srcCols[table][target] = source
}

// sourceCols turns column names of the target into the names the source knows.
func (c *dbzCutSource) sourceCols(table string, cols []string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, len(cols))
	for i, n := range cols {
		out[i] = n
		if s, ok := c.srcCols[table][n]; ok {
			out[i] = s
		}
	}
	return out
}

// targetCols folds column names that the source's catalog gave (a foreign key) to the names of the target.
func (c *dbzCutSource) targetCols(cols []string) []string {
	out := make([]string, len(cols))
	for i, n := range cols {
		out[i] = cce.TargetColumnName(cce.Kind(c.kind), c.m.NameCase, n)
	}
	return out
}
