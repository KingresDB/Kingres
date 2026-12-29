// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package intransfer

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// The facts reader of the source of an incoming transfer (design section 11, "What the source must have, and what is read first"). It runs the catalog queries of
// PostgreSQL 15 to 19 on one session of the source and turns them into the input of livetransfer.PreflightIn plus the facts that the distribution assistant and the
// stream need. It writes nothing on the source: the session is read only (ReadOnlySession).

// Execer is the part of a pgx connection that sets up the session.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ReadOnlySession sets the session of the facts reader as the design says: read only, a statement timeout of 30 s and the application name of the transfer.
func ReadOnlySession(ctx context.Context, e Execer) error {
	for _, s := range []string{"SET default_transaction_read_only = on", "SET statement_timeout = '30s'", "SET application_name = 'kingres-transfer'"} {
		if _, err := e.Exec(ctx, s); err != nil {
			return fmt.Errorf("intransfer: the session of the source cannot be set up: %w", err)
		}
	}
	return nil
}

// Selection says what the person asked for.
type Selection struct {
	// Tables are the tables of the transfer as schema.name; empty means every ordinary table (a partitioned parent is never selected by default: its leaves are).
	Tables []string
	// Publication names a publication that the source's administrator made; empty: the transfer makes its own.
	Publication string
	// MirrorPublication names the publication that the stream of a mirror reads: when it publishes stored generated columns (PostgreSQL 18 and later), the
	// structures of the facts hold them too (ReadSourceFacts sets PublishesGenerated).
	MirrorPublication string
}

// SourceColumn is one column of a source table.
type SourceColumn struct {
	Name      string
	TypeOID   uint32
	TypeMod   int32
	Type      string // format_type
	NotNull   bool
	Generated bool
	Stored    bool // a generated column that is stored (the only kind that a publication can publish, from PostgreSQL 18)
	Identity  byte // 0, 'a' or 'd'
	Hashable  bool // the type has an extended hash function (a candidate for a distribution column)
}

// SourceTableFacts is what is read of one table (relkind r or p) of the source.
type SourceTableFacts struct {
	Schema, Name string
	RelID        uint32
	Partitioned  bool   // a partitioned parent: no rows of its own
	Parent       string // schema.name of the partitioned parent of a leaf, or ""
	Persistence  byte   // p, u or t
	SizeBytes    int64
	RowEstimate  int64
	Identity     byte // pg_class.relreplident: d, n, f or i
	HasKey       bool // the stream can find the row of an update or delete: a primary key (identity d) or a replica identity index (identity i)
	KeyColumns   []string
	PrimaryKey   bool // the table has a primary key, deferrable or not
	// DeferrableKey: the replica identity is the default and the primary key is deferrable. PostgreSQL does not identify changed rows by such a key, so a table in a
	// publication that publishes updates and deletes refuses the application's own UPDATE and DELETE.
	DeferrableKey bool
	NotOwned      bool // the role neither owns the table nor is a member of its owner
	Columns       []SourceColumn
	// Structure is the table as the stream's Relation message will describe it (generated columns are not sent, unless the publication of the stream publishes
	// the stored ones), and Digest is its digest in hex: the stream's
	// Relation messages are compared with it (the type names the stream uses come from TypeNamer).
	Structure *cce.Structure
	Digest    string
}

// Name returns schema.name.
func (t SourceTableFacts) QName() string { return t.Schema + "." + t.Name }

// ForeignKey is a foreign key between two tables of the source.
type ForeignKey struct {
	Table, RefTable     string // schema.name
	Columns, RefColumns []string
}

// SourceFacts is everything the reader found.
type SourceFacts struct {
	Major             int
	WALLevel          string
	MaxSlots          int
	UsedSlots         int
	MaxSenders        int
	UsedSenders       int
	WALSenderTimeout  string
	MaxSlotWALKeep    string
	Replication       bool
	Super             bool
	CanLogin          bool
	NoCreate          bool // the role has no CREATE on the database
	Encoding          string
	Collate, Ctype    string
	LocaleProvider    string
	Tables            []SourceTableFacts
	ForeignKeys       []ForeignKey
	Extensions        []string
	LargeObjects      int
	Publication       *livetransfer.SourcePublication
	PublicationFound  bool
	PublicationTables []string
	// PublicationViaRoot and PublicationTruncate are pubviaroot and pubtruncate of the publication.
	PublicationViaRoot, PublicationTruncate bool
	// PublishesGenerated: the publication of Selection.MirrorPublication publishes stored generated columns.
	PublishesGenerated bool
	// Selected is the list of schema.name of the transfer after the default is applied.
	Selected []string
}

// Table returns the facts of a table by its schema.name.
func (f SourceFacts) Table(q string) (SourceTableFacts, bool) {
	for _, t := range f.Tables {
		if t.QName() == q {
			return t, true
		}
	}
	return SourceTableFacts{}, false
}

// TypeNamer returns the function that the native adapter (pgnative.New) uses to name a column's type: the format_type text of the facts, so that the structure of a
// Relation message has the digest that the facts carry. A type that no table of the facts uses is named by its number.
func (f SourceFacts) TypeNamer() func(oid uint32, mod int32) string {
	m := map[[2]int64]string{}
	for _, t := range f.Tables {
		for _, c := range t.Columns {
			m[[2]int64{int64(c.TypeOID), int64(c.TypeMod)}] = c.Type
		}
	}
	return func(oid uint32, mod int32) string {
		if s, ok := m[[2]int64{int64(oid), int64(mod)}]; ok {
			return s
		}
		return fmt.Sprintf("%d", oid)
	}
}

const userSchemaFilter = `n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'
 AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')`

// ReadSourceFacts reads the facts of the source on q (a session that ReadOnlySession set up) and returns the input of the preflight with them. The input has no
// FreeBytes, CopyWorkers, AllowedExt or RefusedSchema: those are not facts of the source, BuildInInput adds them.
func ReadSourceFacts(ctx context.Context, q Querier, sel Selection) (livetransfer.InInput, SourceFacts, error) {
	var f SourceFacts
	var num int
	if err := q.QueryRow(ctx, `SELECT current_setting('server_version_num')::int, current_setting('wal_level'), current_setting('max_replication_slots')::int,
 current_setting('max_wal_senders')::int, current_setting('wal_sender_timeout'), current_setting('max_slot_wal_keep_size'),
 (SELECT count(*) FROM pg_replication_slots)::int, (SELECT count(*) FROM pg_stat_replication)::int`).
		Scan(&num, &f.WALLevel, &f.MaxSlots, &f.MaxSenders, &f.WALSenderTimeout, &f.MaxSlotWALKeep, &f.UsedSlots, &f.UsedSenders); err != nil {
		return livetransfer.InInput{}, f, fmt.Errorf("intransfer: the settings of the source cannot be read: %w", err)
	}
	f.Major = num / 10000
	var canCreate bool
	if err := q.QueryRow(ctx, `SELECT has_database_privilege(current_user, current_database(), 'CREATE') OR (SELECT rolsuper FROM pg_roles WHERE rolname = current_user)`).Scan(&canCreate); err != nil {
		return livetransfer.InInput{}, f, fmt.Errorf("intransfer: the rights of the role cannot be read: %w", err)
	}
	f.NoCreate = !canCreate
	if err := q.QueryRow(ctx, `SELECT rolreplication, rolsuper, rolcanlogin FROM pg_roles WHERE rolname = current_user`).Scan(&f.Replication, &f.Super, &f.CanLogin); err != nil {
		return livetransfer.InInput{}, f, fmt.Errorf("intransfer: the role of the session cannot be read: %w", err)
	}
	if err := q.QueryRow(ctx, `SELECT pg_encoding_to_char(encoding), datcollate, datctype, datlocprovider::text FROM pg_database WHERE datname = current_database()`).
		Scan(&f.Encoding, &f.Collate, &f.Ctype, &f.LocaleProvider); err != nil {
		return livetransfer.InInput{}, f, fmt.Errorf("intransfer: the database of the session cannot be read: %w", err)
	}
	if err := q.QueryRow(ctx, `SELECT count(*)::int FROM pg_largeobject_metadata`).Scan(&f.LargeObjects); err != nil {
		return livetransfer.InInput{}, f, fmt.Errorf("intransfer: the large objects cannot be counted: %w", err)
	}
	if err := readExtensions(ctx, q, &f); err != nil {
		return livetransfer.InInput{}, f, err
	}
	if sel.MirrorPublication != "" {
		var err error
		if f.PublishesGenerated, err = PublicationCarriesGenerated(ctx, q, f.Major, sel.MirrorPublication); err != nil {
			return livetransfer.InInput{}, f, err
		}
	}
	if err := readTables(ctx, q, &f); err != nil {
		return livetransfer.InInput{}, f, err
	}
	if err := readForeignKeys(ctx, q, &f); err != nil {
		return livetransfer.InInput{}, f, err
	}
	f.Selected = selectedOf(f.Tables, sel.Tables)
	if sel.Publication != "" {
		if err := readPublication(ctx, q, &f, sel.Publication); err != nil {
			return livetransfer.InInput{}, f, err
		}
	}
	return inputOf(f), f, nil
}

func selectedOf(tables []SourceTableFacts, want []string) []string {
	var out []string
	if len(want) == 0 {
		for _, t := range tables {
			if !t.Partitioned {
				out = append(out, t.QName())
			}
		}
	} else {
		out = append(out, want...)
	}
	sort.Strings(out)
	return out
}

func readExtensions(ctx context.Context, q Querier, f *SourceFacts) error {
	rows, err := q.Query(ctx, `SELECT extname::text FROM pg_extension WHERE extname <> 'plpgsql' ORDER BY 1`)
	if err != nil {
		return fmt.Errorf("intransfer: the extensions cannot be read: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		f.Extensions = append(f.Extensions, s)
	}
	return rows.Err()
}

func readTables(ctx context.Context, q Querier, f *SourceFacts) error {
	rows, err := q.Query(ctx, `SELECT c.oid::int8, n.nspname::text, c.relname::text, c.relkind = 'p', c.relpersistence::text, pg_total_relation_size(c.oid), c.reltuples::int8, c.relreplident::text,
 (SELECT pn.nspname || '.' || pc.relname FROM pg_inherits i JOIN pg_class pc ON pc.oid = i.inhparent JOIN pg_namespace pn ON pn.oid = pc.relnamespace
   WHERE i.inhrelid = c.oid AND c.relispartition),
 (c.relreplident = 'd' AND EXISTS (SELECT 1 FROM pg_index x WHERE x.indrelid = c.oid AND x.indisprimary AND x.indimmediate AND x.indisvalid))
  OR (c.relreplident = 'i' AND EXISTS (SELECT 1 FROM pg_index x WHERE x.indrelid = c.oid AND x.indisreplident AND x.indisvalid)),
 coalesce((SELECT array_agg(a.attname::text ORDER BY k.ord) FROM pg_index x CROSS JOIN LATERAL unnest(x.indkey::int2[]) WITH ORDINALITY AS k(attnum, ord)
   JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = k.attnum
   WHERE x.indrelid = c.oid AND CASE WHEN c.relreplident = 'i' THEN x.indisreplident WHEN c.relreplident = 'd' THEN x.indisprimary AND x.indimmediate AND x.indisvalid ELSE false END), '{}'::text[]),
 EXISTS (SELECT 1 FROM pg_index x WHERE x.indrelid = c.oid AND x.indisprimary),
 c.relreplident = 'd' AND EXISTS (SELECT 1 FROM pg_index x WHERE x.indrelid = c.oid AND x.indisprimary AND NOT x.indimmediate),
 NOT (pg_has_role(current_user, c.relowner, 'USAGE') OR (SELECT rolsuper FROM pg_roles WHERE rolname = current_user))
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p') AND `+userSchemaFilter+` ORDER BY n.nspname, c.relname`)
	if err != nil {
		return fmt.Errorf("intransfer: the tables of the source cannot be read: %w", err)
	}
	byOID := map[uint32]int{}
	for rows.Next() {
		var t SourceTableFacts
		var oid int64
		var pers, ident string
		var parent *string
		if err := rows.Scan(&oid, &t.Schema, &t.Name, &t.Partitioned, &pers, &t.SizeBytes, &t.RowEstimate, &ident, &parent, &t.HasKey, &t.KeyColumns, &t.PrimaryKey, &t.DeferrableKey, &t.NotOwned); err != nil {
			rows.Close()
			return err
		}
		t.RelID = uint32(oid)
		t.Persistence, t.Identity = firstByte(pers), firstByte(ident)
		if parent != nil {
			t.Parent = *parent
		}
		byOID[t.RelID] = len(f.Tables)
		f.Tables = append(f.Tables, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	crows, err := q.Query(ctx, `SELECT a.attrelid::int8, a.attname::text, a.atttypid::int8, a.atttypmod, format_type(a.atttypid, a.atttypmod), a.attnotnull, a.attgenerated::text, a.attidentity::text,
 EXISTS (SELECT 1 FROM pg_opclass oc JOIN pg_am am ON am.oid = oc.opcmethod AND am.amname = 'hash' JOIN pg_amproc ap ON ap.amprocfamily = oc.opcfamily AND ap.amproclefttype = oc.opcintype
   WHERE oc.opcintype = a.atttypid AND oc.opcdefault AND ap.amprocnum = 2)
FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p') AND a.attnum > 0 AND NOT a.attisdropped AND `+userSchemaFilter+` ORDER BY a.attrelid, a.attnum`)
	if err != nil {
		return fmt.Errorf("intransfer: the columns of the source cannot be read: %w", err)
	}
	for crows.Next() {
		var rel, typ int64
		var c SourceColumn
		var gen, ident string
		if err := crows.Scan(&rel, &c.Name, &typ, &c.TypeMod, &c.Type, &c.NotNull, &gen, &ident, &c.Hashable); err != nil {
			crows.Close()
			return err
		}
		c.TypeOID, c.Generated, c.Stored, c.Identity = uint32(typ), gen != "", gen == "s", firstByte(ident)
		if i, ok := byOID[uint32(rel)]; ok {
			f.Tables[i].Columns = append(f.Tables[i].Columns, c)
		}
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		return err
	}
	for i := range f.Tables {
		f.Tables[i].Structure = structureOf(f.Tables[i], f.PublishesGenerated)
		d := f.Tables[i].Structure.Digest()
		f.Tables[i].Digest = hex.EncodeToString(d[:])
	}
	return nil
}

func firstByte(s string) byte {
	if s == "" {
		return 0
	}
	return s[0]
}

// PublicationCarriesGenerated says whether a publication publishes stored generated columns (publish_generated_columns = stored, PostgreSQL 18 and later). An older
// server has no such option and no such column of pg_publication; a publication that does not exist publishes nothing.
func PublicationCarriesGenerated(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, major int, name string) (bool, error) {
	if major < 18 {
		return false, nil
	}
	var stored bool
	err := q.QueryRow(ctx, `SELECT pubgencols = 's' FROM pg_catalog.pg_publication WHERE pubname = $1`, name).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("intransfer: the publication cannot be read: %w", err)
	}
	return stored, nil
}

// structureOf builds the structure as the stream's Relation message will give it (pgnative.structure): the columns that are sent (a generated column is sent only
// when it is stored and the publication publishes such columns), in
// order, numbered from 1, nullable, with the key columns of the identity numbered in column order.
func structureOf(t SourceTableFacts, publishesGenerated bool) *cce.Structure {
	st := &cce.Structure{Table: cce.TableName{Schema: t.Schema, Name: t.Name}}
	key := map[string]bool{}
	for _, k := range t.KeyColumns {
		key[k] = true
	}
	n, keyN := 0, 0
	for _, c := range t.Columns {
		if c.Generated && !(c.Stored && publishesGenerated) {
			continue
		}
		n++
		col := cce.Column{Name: c.Name, Ordinal: n, SourceType: c.Type, Nullable: true}
		// REPLICA IDENTITY FULL: pgoutput flags every column as part of the key, so the stream describes the table that way (the applier cannot carry its
		// updates: the report asks for the insert-only acknowledgement, HasKey is false)
		if (t.HasKey && key[c.Name]) || t.Identity == 'f' {
			keyN++
			col.KeyOrdinal = keyN
		}
		st.Columns = append(st.Columns, col)
	}
	return st
}

func readForeignKeys(ctx context.Context, q Querier, f *SourceFacts) error {
	rows, err := q.Query(ctx, `SELECT cn.nspname || '.' || cc.relname, rn.nspname || '.' || rc.relname,
 (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.conkey) WITH ORDINALITY AS k(n, ord) JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.n),
 (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.confkey) WITH ORDINALITY AS k(n, ord) JOIN pg_attribute a ON a.attrelid = c.confrelid AND a.attnum = k.n)
FROM pg_constraint c JOIN pg_class cc ON cc.oid = c.conrelid JOIN pg_namespace cn ON cn.oid = cc.relnamespace
 JOIN pg_class rc ON rc.oid = c.confrelid JOIN pg_namespace rn ON rn.oid = rc.relnamespace
WHERE c.contype = 'f' AND cn.nspname NOT IN ('pg_catalog', 'information_schema') ORDER BY 1, 2, c.conname`)
	if err != nil {
		return fmt.Errorf("intransfer: the foreign keys of the source cannot be read: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k ForeignKey
		if err := rows.Scan(&k.Table, &k.RefTable, &k.Columns, &k.RefColumns); err != nil {
			return err
		}
		f.ForeignKeys = append(f.ForeignKeys, k)
	}
	return rows.Err()
}

// readPublication reads a publication that the source's administrator made: its flags, the tables it names, and whether a row filter or a column list is set on any
// of them (pg_publication_rel.prqual and prattrs, both from PostgreSQL 15). The tables come from pg_get_publication_tables, so a schema publication and FOR ALL
// TABLES are resolved.
func readPublication(ctx context.Context, q Querier, f *SourceFacts, name string) error {
	p := &livetransfer.SourcePublication{Name: name}
	err := q.QueryRow(ctx, `SELECT pubinsert, pubupdate, pubdelete, pubtruncate, pubviaroot, puballtables FROM pg_publication WHERE pubname = $1`, name).
		Scan(&p.Insert, &p.Update, &p.Delete, &f.PublicationTruncate, &f.PublicationViaRoot, &p.AllTables)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // no such publication: PublicationFound stays false and the caller reports it
	}
	if err != nil {
		return fmt.Errorf("intransfer: the publication cannot be read: %w", err)
	}
	f.PublicationFound = true
	p.Truncate = f.PublicationTruncate
	if err := q.QueryRow(ctx, `SELECT coalesce(bool_or(pr.prqual IS NOT NULL), false), coalesce(bool_or(pr.prattrs IS NOT NULL), false)
FROM pg_publication_rel pr JOIN pg_publication pb ON pb.oid = pr.prpubid WHERE pb.pubname = $1`, name).Scan(&p.HasRowFilter, &p.HasColumnList); err != nil {
		return fmt.Errorf("intransfer: the row filters of the publication cannot be read: %w", err)
	}
	rows, err := q.Query(ctx, `SELECT n.nspname::text || '.' || c.relname::text FROM pg_get_publication_tables($1) p JOIN pg_class c ON c.oid = p.relid JOIN pg_namespace n ON n.oid = c.relnamespace ORDER BY 1`, name)
	if err != nil {
		return fmt.Errorf("intransfer: the tables of the publication cannot be read: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		p.Tables = append(p.Tables, s)
	}
	f.Publication = p
	f.PublicationTables = p.Tables
	return rows.Err()
}

func inputOf(f SourceFacts) livetransfer.InInput {
	in := livetransfer.InInput{Major: f.Major, WALLevel: f.WALLevel, MaxSlots: f.MaxSlots, UsedSlots: f.UsedSlots, MaxSenders: f.MaxSenders, UsedSenders: f.UsedSenders,
		Replication: f.Replication || f.Super, CanLogin: f.CanLogin, Selected: f.Selected, Extensions: f.Extensions, LargeObjects: f.LargeObjects, Publication: f.Publication,
		NoCreate: f.NoCreate, StructureDigests: map[string]string{}}
	for _, t := range f.Tables {
		in.Tables = append(in.Tables, livetransfer.SourceTable{Schema: t.Schema, Name: t.Name, HasKey: t.HasKey, DeferrableKey: t.DeferrableKey, Persistence: t.Persistence, SizeBytes: t.SizeBytes, NotOwned: t.NotOwned})
		in.StructureDigests[t.QName()] = t.Digest
	}
	return in
}

// BuildParams are the things that are not facts of the source.
type BuildParams struct {
	CopyWorkers int
	AllowedExt  []string
	// FreeBytes is the free space of the data nodes of the cluster after the margin (0: not checked).
	FreeBytes int64
	// RefusedSchema are the kinds that the normaliser of the structure refused (RefusedKinds).
	RefusedSchema []string
	// Ledger is the ledger mode of each table that the choices marked (schema.name to mode).
	Ledger map[string]string
}

// BuildInInput completes the input that ReadSourceFacts returned with the cluster's side and with the selection after the administrator's choices (a table left out
// is not selected). It is pure.
func BuildInInput(in livetransfer.InInput, selected []string, p BuildParams) livetransfer.InInput {
	in.Selected = append([]string(nil), selected...)
	sort.Strings(in.Selected)
	in.CopyWorkers, in.AllowedExt, in.FreeBytes, in.RefusedSchema = p.CopyWorkers, p.AllowedExt, p.FreeBytes, p.RefusedSchema
	if len(p.Ledger) > 0 {
		in.Ledger = map[string]string{}
		for q, m := range p.Ledger {
			in.Ledger[q] = m
		}
	}
	return in
}

// DatabaseLocale returns the encoding and locale of the source in the form of CREATE DATABASE, for the private database (DXR-19).
func (f SourceFacts) DatabaseLocale() string {
	return strings.Join([]string{f.Encoding, f.Collate, f.Ctype}, "|")
}
