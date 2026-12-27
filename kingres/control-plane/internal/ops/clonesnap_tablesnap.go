// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The snapshots of a table (phase 23, design section 14, build step 12): the rows of a table are copied into a table of the schema kingres_snapshot of the same database by one
// statement that sees both tables. This file is the ordinary class (one node: the map group primary of a sharded database); a reference or a distributed table needs the cut
// across groups and is refused with the reason.

// KindTableSnapshotCreate and KindTableSnapshotDelete are the task kinds of the snapshots of a table.
const (
	KindTableSnapshotCreate = task.KindTableSnapshotCreate
	KindTableSnapshotDelete = task.KindTableSnapshotDelete
)

// SnapshotSchema is the schema of the database that holds the snapshots of its tables.
const SnapshotSchema = "kingres_snapshot"

// The names of the steps of table.snapshot.create and table.snapshot.delete (19).
const (
	stepTSCheck     = "Check the request"
	stepTSMake      = "Make the snapshot table"
	stepTSCopy      = "Copy the rows"
	stepTSVerify    = "Check the copy"
	stepTSRecord    = "Record the snapshot"
	stepTSDelCheck  = "Check the snapshot"
	stepTSDelDrop   = "Drop the snapshot table"
	stepTSDelRecord = "Remove the record"
)

// The classes of a table that a snapshot knows.
const (
	tsClassOrdinary    = "ordinary"
	tsClassReference   = "reference"
	tsClassDistributed = "distributed"
	tsClassOther       = "other"
)

// tableSnapInput is the input of table.snapshot.create. TableClass is the field that the exclusion rules read (5.4): a snapshot of a reference or a distributed table closes
// the database for the barrier and is a closing task; one of an ordinary table is not.
type tableSnapInput struct {
	Database   string     `json:"database"`
	Schema     string     `json:"schema"`
	Table      string     `json:"table"`
	TableClass string     `json:"tableClass"`
	Snapshot   int64      `json:"snapshotId"`
	Nonce      string     `json:"nonce"`
	Label      string     `json:"label"`
	Note       string     `json:"note"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	Actor      string     `json:"actor"`
}

// physical is the name of the snapshot table in the schema kingres_snapshot: t, the id and the nonce.
func (in tableSnapInput) physical() string { return tableSnapshotName(in.Snapshot, in.Nonce) }

func tableSnapshotName(id int64, nonce string) string {
	return "t" + strconv.FormatInt(id, 10) + "_" + nonce
}

// tableSnapDeleteInput is the input of table.snapshot.delete. The field snapshot is the one the exclusion rules read: a delete is refused while a going back uses the snapshot.
type tableSnapDeleteInput struct {
	Snapshot int64  `json:"snapshot"`
	Actor    string `json:"actor"`
}

func (o *Ops) tableSnapshotCreateDefinition() task.Definition {
	return task.Definition{
		Kind: KindTableSnapshotCreate,
		Steps: []task.Step{
			{Name: stepTSCheck, Run: o.tsStepCheck},
			{Name: stepTSMake, Run: o.tsStepMake},
			{Name: stepTSCopy, Interruptible: true, Run: o.tsStepCopy},
			{Name: stepTSVerify, Run: o.tsStepVerify},
			{Name: stepTSRecord, Run: o.tsStepRecord},
		},
		OnFail: func(ctx context.Context, t task.Task) { o.tsOnFail(ctx, t) },
	}
}

func (o *Ops) tableSnapshotDeleteDefinition() task.Definition {
	return task.Definition{
		Kind: KindTableSnapshotDelete,
		Steps: []task.Step{
			{Name: stepTSDelCheck, Run: o.tsDelCheck},
			{Name: stepTSDelDrop, Run: o.tsDelDrop},
			{Name: stepTSDelRecord, Run: o.tsDelRecord},
		},
	}
}

// ---------------------------------------------------------------- what the catalog says of the table (14.1)

// tsFacts is what the catalog of the database says of one table: whether it is there, what kind it is, and what a snapshot needs to judge it.
type tsFacts struct {
	Exists      bool
	Oid         uint32
	Kind        string
	Persistence string
	IsPartition bool
	Method      string
	Extension   bool
	Total       int64
	Heap        int64
	Rows        *int64
	Signature   string
	Class       string
	Ledger      bool
	Code        string
	// DistColumn and Colocation are the distribution column and the colocation group of a hash-distributed table (14.1).
	DistColumn string
	Colocation int32
	// Nested says that the bucket partitions of a distributed table are partitioned again by the user (a user-partitioned distributed table).
	Nested bool
	// ColumnarLeaves says that a leaf of a partitioned table is columnar (a columnar distributed table, or a table partitioned by the user with columnar partitions).
	ColumnarLeaves bool
	// PartDigest and PartCount describe the partitions of a partitioned table (name and bound of each, in name order): a going back says when they changed (14.1, 15.3).
	PartDigest string
	PartCount  int
	// Inherits says that the table takes part in classic inheritance (INHERITS): it has a child that is not a partition, or it is a child itself. TRUNCATE of a parent empties its
	// children, and a copy of it holds their rows, so such a table is refused (14.1).
	Inherits bool
}

// snapshotSchemaNames are the schemas whose tables are never snapshotted.
func systemSnapshotSchema(s string) bool {
	switch s {
	case "pg_catalog", "information_schema", "kingres", "kingres_cp", "kingres_ledger", "kingres_snapshot", "kingres_transfer", "kingres_columnar", "kingres_timepart":
		return true
	}
	return strings.HasPrefix(s, "pg_")
}

// signatureSQL is the signature of a table: a digest of its columns (name, type, not null, generated, collation) in order. A snapshot that was taken of a table with another
// signature is not the table's any more (14.5).
const signatureSQL = `(SELECT pg_catalog.md5(coalesce(pg_catalog.string_agg(a.attname::pg_catalog.text || ':' || pg_catalog.format_type(a.atttypid, a.atttypmod) || ':' || a.attnotnull::pg_catalog.text
		|| ':' || a.attgenerated::pg_catalog.text || ':' || a.attcollation::pg_catalog.text, ',' ORDER BY a.attnum), ''))
	FROM pg_catalog.pg_attribute a WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped)`

// tsQuerier is a session of the service role in a database of a user: it reads, and the gate of the extensions reads through it.
type tsQuerier interface {
	extguard.Querier
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// readTableFacts reads the facts of schema.table on a session of the service role in its database. The reads below the schemas of the extensions are gated (rule 12).
func readTableFacts(ctx context.Context, q tsQuerier, schema, table string) (tsFacts, error) {
	var f tsFacts
	err := q.QueryRow(ctx, `SELECT c.oid::pg_catalog.oid, c.relkind::pg_catalog.text, c.relpersistence::pg_catalog.text, c.relispartition, coalesce(am.amname, '')::pg_catalog.text,
			EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objid = c.oid AND d.deptype = 'e'),
			-- a partitioned table has no storage of its own: its size is the size of its leaves on this node (for a distributed table, the buckets that this node holds)
			CASE WHEN c.relkind = 'p' THEN (SELECT coalesce(sum(pg_catalog.pg_total_relation_size(t.relid)), 0)::pg_catalog.int8 FROM pg_catalog.pg_partition_tree(c.oid) t WHERE t.isleaf)
				ELSE pg_catalog.pg_total_relation_size(c.oid)::pg_catalog.int8 END,
			CASE WHEN c.relkind = 'p' THEN (SELECT coalesce(sum(pg_catalog.pg_relation_size(t.relid)), 0)::pg_catalog.int8 FROM pg_catalog.pg_partition_tree(c.oid) t WHERE t.isleaf)
				ELSE pg_catalog.pg_relation_size(c.oid)::pg_catalog.int8 END,
			CASE WHEN c.reltuples < 0 THEN NULL ELSE c.reltuples::pg_catalog.int8 END, `+signatureSQL+`,
			EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class ch ON ch.oid = i.inhrelid WHERE i.inhparent = c.oid AND ch.relkind = 'p'),
			CASE WHEN c.relkind = 'p' THEN EXISTS (SELECT 1 FROM pg_catalog.pg_partition_tree(c.oid) t JOIN pg_catalog.pg_class l ON l.oid = t.relid JOIN pg_catalog.pg_am a2 ON a2.oid = l.relam WHERE t.isleaf AND a2.amname = 'columnar') ELSE false END,
			CASE WHEN c.relkind = 'p' THEN (SELECT coalesce(pg_catalog.md5(pg_catalog.string_agg(l.relname::pg_catalog.text || ' ' || coalesce(pg_catalog.pg_get_expr(l.relpartbound, l.oid), ''), ',' ORDER BY l.relname)), '')
				FROM pg_catalog.pg_partition_tree(c.oid) t JOIN pg_catalog.pg_class l ON l.oid = t.relid WHERE t.level > 0) ELSE '' END,
			CASE WHEN c.relkind = 'p' THEN (SELECT count(*) FROM pg_catalog.pg_partition_tree(c.oid) t WHERE t.level > 0)::pg_catalog.int4 ELSE 0 END,
			(EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class ch ON ch.oid = i.inhrelid WHERE i.inhparent = c.oid AND NOT ch.relispartition)
				OR (NOT c.relispartition AND EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i WHERE i.inhrelid = c.oid)))
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace LEFT JOIN pg_catalog.pg_am am ON am.oid = c.relam
		WHERE n.nspname = $1::pg_catalog.text AND c.relname = $2::pg_catalog.text`, schema, table).
		Scan(&f.Oid, &f.Kind, &f.Persistence, &f.IsPartition, &f.Method, &f.Extension, &f.Total, &f.Heap, &f.Rows, &f.Signature, &f.Nested, &f.ColumnarLeaves, &f.PartDigest, &f.PartCount, &f.Inherits)
	if errors.Is(err, pgx.ErrNoRows) {
		return tsFacts{}, nil
	}
	if err != nil {
		return tsFacts{}, err
	}
	f.Exists = true
	f.Class = tsClassOrdinary
	if ok, err := extUsable(ctx, q, extguard.Shard); err != nil {
		return f, err
	} else if ok {
		var method, col *string
		var coloc *int32
		if err := q.QueryRow(ctx, `SELECT dt.method::pg_catalog.text, dt.dist_column::pg_catalog.text, dt.colocation_id FROM kingres.dist_table dt WHERE dt.relid::pg_catalog.oid = $1::pg_catalog.oid`, f.Oid).Scan(&method, &col, &coloc); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return f, err
		}
		switch {
		case method == nil:
		case *method == "reference":
			f.Class = tsClassReference
		default:
			f.Class = tsClassDistributed
			if col != nil {
				f.DistColumn = *col
			}
			if coloc != nil {
				f.Colocation = *coloc
			}
		}
	}
	if ok, err := extUsable(ctx, q, extguard.Ledger); err != nil {
		return f, err
	} else if ok {
		if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres.ledger_table lt WHERE lt.relid::pg_catalog.oid = $1::pg_catalog.oid)`, f.Oid).Scan(&f.Ledger); err != nil {
			return f, err
		}
	}
	return f, nil
}

// planClass is the class the plan names: other for a table that is no ordinary, reference or distributed table (a partition, a view, an unlogged or columnar table, a table of
// the system or of an extension).
func (f tsFacts) planClass(schema string) string {
	if !f.Exists || !f.snapshotKind() || f.IsPartition || f.Persistence != "p" || f.Extension || systemSnapshotSchema(schema) || f.clusterUnverified() || f.Inherits {
		return tsClassOther
	}
	return f.Class
}

// snapshotKind says that the relation is of a kind that a snapshot can be taken of: a table, the parent of a hash-distributed table (which PostgreSQL knows as a partitioned
// table: its partitions are the buckets), or the parent of a table that the user partitioned (an ordinary one, step 14).
func (f tsFacts) snapshotKind() bool {
	return f.Kind == "r" || (f.Kind == "p" && (f.Class == tsClassDistributed || f.Class == tsClassOrdinary))
}

// partitionedOrdinary says that the table is partitioned by the user and lives on one node (14.1): its snapshot is one plain table that holds the rows of every partition.
func (f tsFacts) partitionedOrdinary() bool { return f.Kind == "p" && f.Class == tsClassOrdinary }

// columnar says that the table keeps its rows in the columnar access method (an ordinary table, 14.1): its snapshot is a columnar table too.
func (f tsFacts) columnar() bool { return f.Kind == "r" && f.Method == "columnar" }

// clusterUnverified says that the table is a cluster table of a kind whose snapshot and going back only a cluster test can decide (T18, 14.1): a distributed table that the user
// partitioned (its bucket partitions are partitioned again) or that is columnar, and a reference table that is columnar. They are refused with the reason until T18 passes.
func (f tsFacts) clusterUnverified() bool {
	switch f.Class {
	case tsClassDistributed:
		return f.Nested || f.ColumnarLeaves
	case tsClassReference:
		return f.Method == "columnar"
	}
	return false
}

// layout is what the snapshot of the table is: heap (a plain table), columnar (a columnar table) or partitioned (one plain table that holds every partition's rows).
func (f tsFacts) layout() string {
	switch {
	case f.partitionedOrdinary():
		return "partitioned"
	case f.columnar():
		return "columnar"
	}
	return "heap"
}

// refusals are the refusals of 14.1 for a table, in the order of the table of the design; each has the code of the problem list and says why.
func (f tsFacts) refusals(schema, table string) []api.GoBackNote {
	n := func(code problem.Code, detail string) []api.GoBackNote {
		return []api.GoBackNote{{Code: string(code), Detail: detail}}
	}
	name := schema + "." + table
	switch {
	case !f.Exists:
		return n(problem.NotFound, "The table does not exist.")
	case systemSnapshotSchema(schema) || f.Extension:
		return n(problem.TableNotSupported, name+" is a table of the system or of an extension.")
	case f.Ledger:
		return n(problem.TableIsLedger, name+" is under ledger control: a ledger table is never copied or reloaded.")
	case f.Inherits:
		return n(problem.TableNotSupported, name+" takes part in inheritance (INHERITS): TRUNCATE of a parent empties its children and a copy of it holds their rows, so a snapshot of it, and a going back, would change tables that are not this one.")
	case f.clusterUnverified():
		return n(problem.TableNotSupported, name+" is a distributed or reference table that is partitioned by the user or columnar: a snapshot of it waits for the cluster test (T18) and is not supported in this release.")
	case !f.snapshotKind():
		return n(problem.TableNotSupported, name+" is not an ordinary, a reference or a distributed table (a view, a foreign table or a sequence).")
	case f.IsPartition:
		return n(problem.TableNotSupported, name+" is a partition; snapshot the partitioned table.")
	case f.Persistence != "p":
		return n(problem.TableNotSupported, name+" is an unlogged or a temporary table.")
	}
	return nil
}

// ---------------------------------------------------------------- the request, the plan and the limits (14.3, 14.4)

// tableSnapshotLimits are the limits of the table against what it holds now (any state but failed).
func (o *Ops) tableSnapshotLimits(ctx context.Context, db, schema, table string, s clonesnap.Settings) (api.TableSnapshotLimits, error) {
	l := api.TableSnapshotLimits{MaxPerTable: s.TableSnapshots.MaxPerTable, MaxBytes: s.TableSnapshots.MaxBytes}
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*)::int, coalesce(sum(bytes_total), 0)::bigint FROM kingres_cp.table_snapshot WHERE database_name = $1 AND schema_name = $2 AND table_name = $3 AND state <> 'failed'`,
			db, schema, table).Scan(&l.Count, &l.TotalBytes)
	})
	return l, err
}

func (o *Ops) tableSnapshotsEnabled(ctx context.Context) (clonesnap.Settings, error) {
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return s, err
	}
	if !s.TableSnapshots.Enabled {
		return s, problem.New(problem.CloneSnapshotDisabled, "Snapshots of tables are turned off. An administrator turns them on in the settings of clone and snapshot (tableSnapshots.enabled).")
	}
	return s, nil
}

// requireDatabase answers 404 for a database that does not exist or that clients may not use.
func (o *Ops) requireDatabase(ctx context.Context, db string) error {
	names, err := o.databaseNames(ctx)
	if err != nil {
		return err
	}
	for _, n := range names {
		if n == db && dbNameRE.MatchString(db) && !protectedDB[db] {
			return nil
		}
	}
	return problem.New(problem.NotFound, "The database does not exist.")
}

// tablePlanOf reads the catalog and makes the plan: the facts, the refusals of 14.1, the trust check and the limits. The caller that starts the task takes the first refusal.
func (o *Ops) tablePlanOf(ctx context.Context, db, schema, table string, s clonesnap.Settings) (api.TableSnapshotPlan, tsFacts, error) {
	plan := api.TableSnapshotPlan{Database: db, Schema: schema, Table: table, Layout: "heap", Cut: "statement", Warnings: []string{}, Refusals: []api.GoBackNote{}}
	var f tsFacts
	err := o.asServiceRO(ctx, db, func(tx pgx.Tx) error {
		var err error
		if f, err = readTableFacts(ctx, tx, schema, table); err != nil {
			return err
		}
		if len(f.refusals(schema, table)) == 0 {
			// The copy runs as the service role: nothing that the table reaches may carry code of a role that is not a superuser (the walk of the import, R8).
			if what, err := reachFinding(ctx, tx, qualifiedText(schema, table)); err != nil {
				return err
			} else if what != "" {
				f.Code = what
			}
		}
		return nil
	})
	if err != nil {
		return plan, f, err
	}
	plan.TableClass = f.planClass(schema)
	if f.Exists {
		plan.Layout = f.layout()
	}
	plan.Bytes, plan.Rows = f.Total, f.Rows
	if plan.TableClass == tsClassDistributed {
		plan.Cut = "barrier"
	}
	plan.Refusals = append(plan.Refusals, f.refusals(schema, table)...)
	if f.Code != "" {
		plan.Refusals = append(plan.Refusals, api.GoBackNote{Code: string(problem.TableHasCode), Detail: fmt.Sprintf("%s.%s reaches %s, which carries code that is not trusted: the copy runs as the service role.", schema, table, f.Code)})
	}
	if !f.Exists {
		return plan, f, nil
	}
	limits, err := o.tableSnapshotLimits(ctx, db, schema, table, s)
	if err != nil {
		return plan, f, err
	}
	plan.Limits, plan.Snapshots = limits, limits.Count
	if limits.MaxPerTable > 0 && limits.Count >= limits.MaxPerTable {
		plan.Refusals = append(plan.Refusals, api.GoBackNote{Code: string(problem.SnapshotLimit), Detail: fmt.Sprintf("the table has %d snapshots, the limit is tableSnapshots.maxPerTable (%d): delete one first.", limits.Count, limits.MaxPerTable)})
	}
	if s.TableSnapshots.MaxBytes > 0 && f.Total > s.TableSnapshots.MaxBytes {
		plan.Refusals = append(plan.Refusals, api.GoBackNote{Code: string(problem.SnapshotLimit), Detail: fmt.Sprintf("the table is %d bytes, more than tableSnapshots.maxBytes (%d): take a snapshot of the database instead.", f.Total, s.TableSnapshots.MaxBytes)})
	}
	if limits.Count > 0 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("the table has %d snapshots that hold %d bytes: every snapshot is a full copy of the rows and stays until it is deleted.", limits.Count, limits.TotalBytes))
	}
	if len(plan.Refusals) == 0 {
		refusals, warnings, err := o.tableClusterFindings(ctx, db, f, plan.TableClass)
		if err != nil {
			return plan, f, err
		}
		plan.Refusals = append(plan.Refusals, refusals...)
		plan.Warnings = append(plan.Warnings, warnings...)
	}
	return plan, f, nil
}

// TableSnapshotPlan is getTableSnapshotPlan: the catalog only, nothing is written and no file is probed.
func (o *Ops) TableSnapshotPlan(ctx context.Context, db, schema, table string) (api.TableSnapshotPlan, error) {
	s, err := o.tableSnapshotsEnabled(ctx)
	if err != nil {
		return api.TableSnapshotPlan{}, err
	}
	if err := o.requireDatabase(ctx, db); err != nil {
		return api.TableSnapshotPlan{}, err
	}
	plan, f, err := o.tablePlanOf(ctx, db, schema, table, s)
	if err != nil {
		return plan, err
	}
	if !f.Exists {
		return plan, problem.New(problem.NotFound, "The table does not exist.")
	}
	return plan, nil
}

func (o *Ops) nextTableSnapshotID(ctx context.Context) (int64, error) {
	var id int64
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT pg_catalog.nextval(pg_catalog.pg_get_serial_sequence('kingres_cp.table_snapshot', 'id'))::pg_catalog.int8`).Scan(&id)
	})
	return id, err
}

// CreateTableSnapshot is createTableSnapshot (POST .../tables/{table}/snapshots): the checks in the order of the answers they give, then the task table.snapshot.create.
func (o *Ops) CreateTableSnapshot(ctx context.Context, req clonesnap.TableSnapshotRequest, actor string) (task.Task, error) {
	s, err := o.tableSnapshotsEnabled(ctx)
	if err != nil {
		return task.Task{}, err
	}
	if err := o.requireDatabase(ctx, req.Database); err != nil {
		return task.Task{}, err
	}
	var bad []problem.FieldError
	if n := len([]rune(req.Label)); n > clonesnap.SnapshotMaxLabel {
		bad = append(bad, field("/label", fmt.Sprintf("must be at most %d characters", clonesnap.SnapshotMaxLabel), "invalid"))
	}
	if n := len([]rune(req.Note)); n > clonesnap.SnapshotMaxNote {
		bad = append(bad, field("/note", fmt.Sprintf("must be at most %d characters", clonesnap.SnapshotMaxNote), "invalid"))
	}
	if req.ExpireAfterDays != nil && (*req.ExpireAfterDays < 0 || *req.ExpireAfterDays > 3650) {
		bad = append(bad, field("/expireAfterDays", "must be between 0 (never) and 3650", "invalid"))
	}
	if len(bad) > 0 {
		return task.Task{}, problem.Validation("The request is invalid.", bad...)
	}
	plan, f, err := o.tablePlanOf(ctx, req.Database, req.Schema, req.Table, s)
	if err != nil {
		return task.Task{}, err
	}
	if !f.Exists {
		return task.Task{}, problem.New(problem.NotFound, "The table does not exist.")
	}
	if rec, err := o.readClosure(ctx, req.Database); err != nil {
		return task.Task{}, err
	} else if rec != nil {
		return task.Task{}, problem.New(problem.DatabaseClosed, fmt.Sprintf("The database is closed by task %d.", rec.Task))
	}
	// The copy runs as the service role: the one check that stops a role from copying a table it could not read.
	var allowed bool
	if err := o.asServiceRO(ctx, req.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce((SELECT r.rolsuper OR pg_catalog.has_table_privilege(r.oid, $2::pg_catalog.oid, 'SELECT') FROM pg_catalog.pg_roles r WHERE r.rolname = $1::pg_catalog.text), false)`,
			actor, f.Oid).Scan(&allowed)
	}); err != nil {
		return task.Task{}, err
	}
	if !allowed {
		return task.Task{}, problem.New(problem.Forbidden, "The role cannot read the table, so it cannot have it copied.")
	}
	if len(plan.Refusals) > 0 {
		r := plan.Refusals[0]
		return task.Task{}, problem.New(problem.Code(r.Code), r.Detail)
	}
	nonce, err := newNonce()
	if err != nil {
		return task.Task{}, err
	}
	id, err := o.nextTableSnapshotID(ctx)
	if err != nil {
		return task.Task{}, err
	}
	var expires *time.Time
	if req.ExpireAfterDays != nil && *req.ExpireAfterDays > 0 {
		t := time.Now().Add(time.Duration(*req.ExpireAfterDays) * 24 * time.Hour)
		expires = &t
	}
	in := tableSnapInput{Database: req.Database, Schema: req.Schema, Table: req.Table, TableClass: f.Class, Snapshot: id, Nonce: nonce, Label: req.Label, Note: req.Note, ExpiresAt: expires, Actor: actor}
	return o.StartTask(ctx, KindTableSnapshotCreate, "table", tableSubject(req.Database, req.Schema, req.Table), in, actor)
}

// ---------------------------------------------------------------- the steps of table.snapshot.create

func (o *Ops) tsInputOf(env *task.Env) (tableSnapInput, error) {
	in, err := inputOf[tableSnapInput](env.Task)
	if err != nil {
		return in, err
	}
	if !dbNameRE.MatchString(in.Database) || protectedDB[in.Database] || in.Schema == "" || in.Table == "" || in.Snapshot < 1 || !nonceFormat(in.Nonce) {
		return in, closureErr(problem.ValidationFailed, false, "the task input names no table that can be snapshotted")
	}
	return in, nil
}

// snapshotTableName is the quoted name of the table of the snapshot.
func snapshotTableName(name string) string {
	return pgx.Identifier{SnapshotSchema, name}.Sanitize()
}

func sourceTableName(schema, table string) string { return pgx.Identifier{schema, table}.Sanitize() }

// tsStepCheck is "Check the request": the checks again, because the world may have changed since the request was made. The count of the limit leaves this task's own row out.
func (o *Ops) tsStepCheck(ctx context.Context, env *task.Env) error {
	in, err := o.tsInputOf(env)
	if err != nil {
		return err
	}
	s, err := o.tableSnapshotsEnabled(ctx)
	if err != nil {
		return closureErr(problem.CloneSnapshotDisabled, false, "snapshots of tables are turned off")
	}
	if err := o.requireDatabase(ctx, in.Database); err != nil {
		return closureErr(problem.NotFound, false, "the database %s does not exist", in.Database)
	}
	if rec, err := o.readClosure(ctx, in.Database); err != nil {
		return err
	} else if rec != nil {
		return closureErr(problem.DatabaseClosed, false, "the database is closed by task %d", rec.Task)
	}
	plan, f, err := o.tablePlanOf(ctx, in.Database, in.Schema, in.Table, s)
	if err != nil {
		return err
	}
	if !f.Exists {
		return closureErr(problem.NotFound, false, "the table %s.%s does not exist", in.Schema, in.Table)
	}
	resumed := o.tsRowExists(ctx, in.Snapshot)
	for _, r := range plan.Refusals {
		// A task that is resumed after its row was made counts its own row: that is not a refusal.
		if (r.Code == string(problem.SnapshotLimit) || r.Code == string(problem.InsufficientDisk)) && resumed {
			continue
		}
		return closureErr(problem.Code(r.Code), false, "%s", r.Detail)
	}
	return env.SetDetail(ctx, fmt.Sprintf("%s.%s is %d bytes, the copy is %s", in.Schema, in.Table, f.Total, in.physical()))
}

func (o *Ops) tsRowExists(ctx context.Context, id int64) bool {
	var n int
	_ = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*)::int FROM kingres_cp.table_snapshot WHERE id = $1`, id).Scan(&n)
	})
	return n > 0
}

// snapshotComment is the comment of a snapshot table: the document that lets the registry be rebuilt by reading the database (after a clone, a going back or a restore, 14.2).
type snapshotComment struct {
	ID        int64      `json:"kingresTableSnapshot"`
	Schema    string     `json:"schema"`
	Table     string     `json:"table"`
	Label     string     `json:"label"`
	Note      string     `json:"note"`
	Class     string     `json:"class"`
	Signature string     `json:"signature"`
	BoundOid  uint32     `json:"boundOid"`
	TakenAt   *time.Time `json:"takenAt,omitempty"`
	TakenBy   string     `json:"takenBy"`
	Rows      *int64     `json:"rows,omitempty"`
	Bytes     *int64     `json:"bytes,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// ReloadedBy is the marker of a going back (15.4): the id of the reload whose transaction wrote it, so that a step that finds it knows the transaction committed.
	ReloadedBy string `json:"reloadedBy,omitempty"`
	// Layout, PartDigest and PartCount say what the table was when the snapshot was taken (14.1): heap, columnar or partitioned, and for a partitioned table the digest and the
	// number of its partitions.
	Layout     string `json:"layout,omitempty"`
	PartDigest string `json:"partDigest,omitempty"`
	PartCount  int    `json:"partCount,omitempty"`
}

// snapshotCommentOf reads the document of a snapshot table, so that a step that writes it again keeps what an earlier step recorded.
func (o *Ops) snapshotCommentOf(ctx context.Context, db, name string) (snapshotComment, error) {
	var comment string
	err := o.asServiceRO(ctx, db, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce(pg_catalog.obj_description($1::pg_catalog.text::pg_catalog.regclass, 'pg_class'), '')`, snapshotTableName(name)).Scan(&comment)
	})
	var d snapshotComment
	if err != nil {
		return d, err
	}
	_ = json.Unmarshal([]byte(comment), &d)
	return d, nil
}

// tsStepMake is "Make the snapshot table": the row first (state creating), then the table with the columns of the source and nothing else, owned by the service role, closed to
// everyone else, with the comment that names it.
func (o *Ops) tsStepMake(ctx context.Context, env *task.Env) error {
	in, err := o.tsInputOf(env)
	if err != nil {
		return err
	}
	return o.tsMake(ctx, in, env.Task.ID)
}

// tsMake makes the row and the empty table of the snapshot that in describes; the task of a going back uses it for the table of the state before (15.3).
func (o *Ops) tsMake(ctx context.Context, in tableSnapInput, taskID int64) error {
	var f tsFacts
	if err := o.asServiceRO(ctx, in.Database, func(tx pgx.Tx) error {
		var err error
		f, err = readTableFacts(ctx, tx, in.Schema, in.Table)
		return err
	}); err != nil {
		return err
	}
	if !f.Exists {
		return closureErr(problem.NotFound, false, "the table %s.%s does not exist", in.Schema, in.Table)
	}
	phys := in.physical()
	if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.table_snapshot (id, database_name, schema_name, table_name, label, state, table_class, snapshot_table, signature, bound_table_oid, taken_by, task_id, expires_at, note) OVERRIDING SYSTEM VALUE
			SELECT $1, $2, $3, $4, $5, 'creating', $6, $7, $8, $9::pg_catalog.oid, $10, $11, $12, $13 WHERE NOT EXISTS (SELECT 1 FROM kingres_cp.table_snapshot WHERE id = $1)`,
			in.Snapshot, in.Database, in.Schema, in.Table, in.Label, in.TableClass, phys, f.Signature, f.Oid, in.Actor, taskID, in.ExpiresAt, in.Note)
		return err
	}); err != nil {
		return err
	}
	doc, _ := json.Marshal(snapshotComment{ID: in.Snapshot, Schema: in.Schema, Table: in.Table, Label: in.Label, Note: in.Note, Class: in.TableClass, Signature: f.Signature, BoundOid: f.Oid, TakenBy: in.Actor, ExpiresAt: in.ExpiresAt,
		Layout: f.layout(), PartDigest: f.PartDigest, PartCount: f.PartCount})
	snap, src := snapshotTableName(phys), sourceTableName(in.Schema, in.Table)
	if f.planClass(in.Schema) != in.TableClass {
		return closureErr(problem.TableChanged, false, "the table %s.%s is a %s table now and was a %s table when the snapshot was asked for", in.Schema, in.Table, f.planClass(in.Schema), in.TableClass)
	}
	if err := o.asService(ctx, in.Database, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS `+pgx.Identifier{SnapshotSchema}.Sanitize()); err != nil {
			return err
		}
		// A schema that a user made first must not be one that a user owns: the owner of a schema may drop and rename what is in it.
		var super bool
		if err := tx.QueryRow(ctx, `SELECT r.rolsuper FROM pg_catalog.pg_namespace n JOIN pg_catalog.pg_roles r ON r.oid = n.nspowner WHERE n.nspname = $1::pg_catalog.text`, SnapshotSchema).Scan(&super); err != nil {
			return err
		}
		if !super {
			return closureErr(problem.TableNotSupported, false, "the schema %s is not owned by a superuser; it is for the snapshots of KingresDB and nothing else", SnapshotSchema)
		}
		if _, err := tx.Exec(ctx, `REVOKE ALL ON SCHEMA `+pgx.Identifier{SnapshotSchema}.Sanitize()+` FROM PUBLIC`); err != nil {
			return err
		}
		var there bool
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.to_regclass($1::pg_catalog.text) IS NOT NULL`, snap).Scan(&there); err != nil {
			return err
		}
		if !there {
			using := ""
			if f.columnar() {
				using = " USING columnar" // LIKE does not carry the access method: a copy of a columnar table is columnar too
			}
			if _, err := tx.Exec(ctx, `CREATE TABLE `+snap+` (LIKE `+src+` EXCLUDING ALL)`+using); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `REVOKE ALL ON TABLE `+snap+` FROM PUBLIC`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `COMMENT ON TABLE `+snap+` IS `+quoteLiteral(string(doc)))
		return err
	}); err != nil {
		return err
	}
	return o.tsPlaceSnapshotTable(ctx, in, f, snap, src)
}

// quoteLiteral is a string literal for a statement that cannot take a parameter (COMMENT).
func quoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// tsStepCopy is "Copy the rows": one statement at READ COMMITTED, a state the table really had; the writers of the table do not wait. A copy that already holds rows is a
// finished one (the statement is atomic), so a repeated step does not copy twice.
func (o *Ops) tsStepCopy(ctx context.Context, env *task.Env) error {
	in, err := o.tsInputOf(env)
	if err != nil {
		return err
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return err
	}
	if o.Service == nil {
		return errors.New("this server has no managed instance")
	}
	c, err := o.Service.ServiceConn(ctx, in.Database)
	if err != nil {
		return closureErr(problem.ServerUnreachable, true, "the service role cannot connect to the database now")
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	snap := snapshotTableName(in.physical())
	rows := int64(0)
	if in.TableClass == tsClassDistributed {
		// The cut across the groups (14.3): the extension raises the barrier, takes the snapshots and copies on every group.
		if rows, err = o.tsCopyDistributed(ctx, c, in, s); err != nil {
			return err
		}
		if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE kingres_cp.table_snapshot SET rows_total = $2 WHERE id = $1`, in.Snapshot, rows)
			return err
		}); err != nil {
			return err
		}
		return env.SetDetail(ctx, fmt.Sprintf("%d rows copied by the cut of every group", rows))
	}
	var have bool
	if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+snap+`)`).Scan(&have); err != nil {
		return err
	}
	if !have {
		if _, err := c.Exec(ctx, `SELECT pg_catalog.set_config('statement_timeout', $1::pg_catalog.text, false)`, strconv.Itoa(s.TableSnapshots.MaxCopySeconds*1000)); err != nil {
			return err
		}
		if err := o.tsCopyChecked(ctx, c, in, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `INSERT INTO `+snap+` SELECT * FROM `+sourceTableName(in.Schema, in.Table))
			if err != nil {
				return closureErr(problem.Unprocessable, true, "the rows could not be copied: %v", firstSentence(err))
			}
			rows = tag.RowsAffected()
			return nil
		}); err != nil {
			return err
		}
	} else if err := c.QueryRow(ctx, `SELECT count(*)::pg_catalog.int8 FROM `+snap).Scan(&rows); err != nil {
		return err
	}
	if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.table_snapshot SET rows_total = $2 WHERE id = $1`, in.Snapshot, rows)
		return err
	}); err != nil {
		return err
	}
	return env.SetDetail(ctx, fmt.Sprintf("%d rows copied", rows))
}

// tsCopyChecked runs the copy in a transaction that holds SHARE UPDATE EXCLUSIVE on the source (writers and readers go on, no change of the definition
// of the table can commit) and checks, under that lock, that the table reaches no untrusted code.
func (o *Ops) tsCopyChecked(ctx context.Context, c *pgx.Conn, in tableSnapInput, copyRows func(tx pgx.Tx) error) error {
	if o.copyHook != nil {
		o.copyHook("beforeLock")
	}
	tx, err := c.Begin(ctx)
	if err != nil {
		return closureErr(problem.ServerUnreachable, true, "the service role cannot start a transaction now")
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `LOCK TABLE `+sourceTableName(in.Schema, in.Table)+` IN SHARE UPDATE EXCLUSIVE MODE`); err != nil {
		return closureErr(problem.SourceBusy, true, "the table could not be locked for the copy: %v", firstSentence(err))
	}
	what, err := reachFinding(ctx, tx, qualifiedText(in.Schema, in.Table))
	if err != nil {
		return err
	}
	if what != "" {
		return closureErr(problem.TableHasCode, false, "%s.%s reaches %s, which carries code that is not trusted: the copy runs as the service role.", in.Schema, in.Table, what)
	}
	if o.copyHook != nil {
		o.copyHook("locked")
	}
	if err := copyRows(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return closureErr(problem.Unprocessable, true, "the rows could not be copied: %v", firstSentence(err))
	}
	return nil
}

// tsStepVerify is "Check the copy": the rows that are in the snapshot table are the rows that the statement said it copied, and the size is read.
func (o *Ops) tsStepVerify(ctx context.Context, env *task.Env) error {
	in, err := o.tsInputOf(env)
	if err != nil {
		return err
	}
	var want *int64
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT rows_total FROM kingres_cp.table_snapshot WHERE id = $1`, in.Snapshot).Scan(&want)
	}); err != nil {
		return err
	}
	var got, bytes int64
	snap := snapshotTableName(in.physical())
	if err := o.asServiceRO(ctx, in.Database, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*)::pg_catalog.int8 FROM `+snap).Scan(&got); err != nil {
			return err
		}
		// A distributed snapshot table is a partitioned table: its size is the size of the buckets that this node holds.
		return tx.QueryRow(ctx, `SELECT CASE WHEN c.relkind = 'p' THEN (SELECT coalesce(sum(pg_catalog.pg_total_relation_size(t.relid)), 0) FROM pg_catalog.pg_partition_tree(c.oid) t WHERE t.isleaf)
			ELSE pg_catalog.pg_total_relation_size(c.oid) END::pg_catalog.int8 FROM pg_catalog.pg_class c WHERE c.oid = $1::pg_catalog.text::pg_catalog.regclass`, snap).Scan(&bytes)
	}); err != nil {
		return err
	}
	if want == nil || *want != got {
		return closureErr(problem.Unprocessable, false, "the snapshot table holds %d rows and the copy said %v", got, want)
	}
	if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.table_snapshot SET bytes_total = $2 WHERE id = $1`, in.Snapshot, bytes)
		return err
	}); err != nil {
		return err
	}
	return env.SetDetail(ctx, fmt.Sprintf("%d rows, %d bytes", got, bytes))
}

// tsStepRecord is "Record the snapshot": the state ready, the time, and the comment of the table with what is now known.
func (o *Ops) tsStepRecord(ctx context.Context, env *task.Env) error {
	in, err := o.tsInputOf(env)
	if err != nil {
		return err
	}
	var rows, bytes *int64
	var sig string
	var oid uint32
	var state string
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT rows_total, bytes_total, signature, bound_table_oid::pg_catalog.oid, state FROM kingres_cp.table_snapshot WHERE id = $1`, in.Snapshot).Scan(&rows, &bytes, &sig, &oid, &state)
	}); err != nil {
		return err
	}
	if state == clonesnap.SnapshotReady {
		return nil
	}
	now := time.Now().UTC().Truncate(time.Second)
	was, err := o.snapshotCommentOf(ctx, in.Database, in.physical())
	if err != nil {
		return err
	}
	doc, _ := json.Marshal(snapshotComment{ID: in.Snapshot, Schema: in.Schema, Table: in.Table, Label: in.Label, Note: in.Note, Class: in.TableClass, Signature: sig, BoundOid: oid,
		TakenAt: &now, TakenBy: in.Actor, Rows: rows, Bytes: bytes, ExpiresAt: in.ExpiresAt, Layout: was.Layout, PartDigest: was.PartDigest, PartCount: was.PartCount})
	if err := o.asService(ctx, in.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `COMMENT ON TABLE `+snapshotTableName(in.physical())+` IS `+quoteLiteral(string(doc)))
		return err
	}); err != nil {
		return err
	}
	if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.table_snapshot SET state = 'ready', taken_at = $2 WHERE id = $1`, in.Snapshot, now)
		return err
	}); err != nil {
		return err
	}
	o.auditEnd(ctx, "createTableSnapshot", "table", tableSubject(in.Database, in.Schema, in.Table), in.Actor, env.Task.ID, true,
		map[string]any{"database": in.Database, "table": in.Schema + "." + in.Table, "snapshot": in.Snapshot, "label": in.Label, "phase": "finished"})
	return env.SetDetail(ctx, fmt.Sprintf("snapshot %d of %s.%s is ready", in.Snapshot, in.Schema, in.Table))
}

// tsOnFail is the OnFail hook: the snapshot table is dropped and the row stays as failed, for the console to show why and to be deleted. A failure after the state ready was
// recorded (the audit) leaves the snapshot as it is.
func (o *Ops) tsOnFail(ctx context.Context, t task.Task) {
	in, err := inputOf[tableSnapInput](t)
	if err != nil || !nonceFormat(in.Nonce) || in.Snapshot < 1 {
		return
	}
	bg := context.WithoutCancel(ctx)
	var state string
	_ = o.asServiceRO(bg, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(bg, `SELECT state FROM kingres_cp.table_snapshot WHERE id = $1`, in.Snapshot).Scan(&state)
	})
	if state == clonesnap.SnapshotReady {
		return
	}
	o.auditEnd(bg, "createTableSnapshot", "table", tableSubject(in.Database, in.Schema, in.Table), in.Actor, t.ID, false,
		map[string]any{"database": in.Database, "table": in.Schema + "." + in.Table, "snapshot": in.Snapshot, "phase": "finished"})
	failed := true
	if err := o.dropSnapshotTable(bg, in.Database, in.physical()); err != nil {
		if o.Log != nil {
			o.Log.Error("the snapshot table of a failed snapshot could not be dropped", "task", t.ID, "database", in.Database, "error", err)
		}
		failed = false
	}
	if failed {
		_ = o.asService(bg, sysdb.Database, func(tx pgx.Tx) error {
			_, err := tx.Exec(bg, `UPDATE kingres_cp.table_snapshot SET state = 'failed' WHERE id = $1 AND state = 'creating'`, in.Snapshot)
			return err
		})
	}
}

// dropSnapshotTable drops a snapshot table of a database. A database that is gone has nothing to drop.
func (o *Ops) dropSnapshotTable(ctx context.Context, db, name string) error {
	if err := o.requireDatabase(ctx, db); err != nil {
		return nil
	}
	return o.asService(ctx, db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DROP TABLE IF EXISTS `+snapshotTableName(name))
		return err
	})
}

// ---------------------------------------------------------------- reading and changing the rows

const tableSnapshotColumns = `id, database_name, schema_name, table_name, label, note, state, table_class, snapshot_table, rows_total, bytes_total, taken_at, taken_by, expires_at, task_id, signature, bound_table_oid::pg_catalog.oid, created_at`

type tableSnapshotRow struct {
	api.TableSnapshot
	signature string
	oid       uint32
}

func scanTableSnapshot(row pgx.Row) (tableSnapshotRow, error) {
	var r tableSnapshotRow
	var takenAt, expires *time.Time
	if err := row.Scan(&r.ID, &r.DatabaseName, &r.Schema, &r.Table, &r.Label, &r.Note, &r.State, &r.TableClass, &r.SnapshotTable, &r.Rows, &r.Bytes, &takenAt, &r.TakenBy, &expires, &r.TaskID, &r.signature, &r.oid, &r.CreatedAt); err != nil {
		return r, err
	}
	r.TakenAt, r.ExpiresAt = takenAt, expires
	r.CannotGoBackBecause = []string{}
	return r, nil
}

// withLiveState reads the table now and gives the states that only the catalog can tell (14.5): the table is gone, or it is not the table the snapshot was taken of. A row that
// is still being made, failed or deleted keeps its state.
func (o *Ops) withLiveState(ctx context.Context, db, schema, table string, rows []tableSnapshotRow) {
	need := false
	for _, r := range rows {
		need = need || r.State == clonesnap.SnapshotReady
	}
	if need {
		o.readLiveState(ctx, db, schema, table, rows)
	}
	// The list says what the row and the catalog say (15.2); the plan of the going back makes the other checks.
	for i := range rows {
		switch rows[i].State {
		case clonesnap.SnapshotReady:
			rows[i].CanGoBack = true
		case "sourceMissing", "sourceChanged":
			rows[i].CannotGoBackBecause = []string{string(problem.TableChanged)}
		default:
			rows[i].CannotGoBackBecause = []string{string(problem.SnapshotNotReady)}
		}
	}
}

// readLiveState reads the table now and turns the state ready of a row into sourceMissing or sourceChanged where the catalog says so.
func (o *Ops) readLiveState(ctx context.Context, db, schema, table string, rows []tableSnapshotRow) {
	var f tsFacts
	if err := o.asServiceRO(ctx, db, func(tx pgx.Tx) error {
		var err error
		f, err = readTableFacts(ctx, tx, schema, table)
		return err
	}); err != nil {
		return // the catalog cannot be read: the state is as it was recorded
	}
	for i := range rows {
		if rows[i].State != clonesnap.SnapshotReady {
			continue
		}
		switch {
		case !f.Exists:
			rows[i].State = "sourceMissing"
		case f.Signature != rows[i].signature || f.Oid != rows[i].oid:
			rows[i].State = "sourceChanged"
		}
	}
}

// ListTableSnapshots is listTableSnapshots: newest first, at most 50, allowed with the part off.
func (o *Ops) ListTableSnapshots(ctx context.Context, db, schema, table string) (api.TableSnapshotList, error) {
	out := api.TableSnapshotList{Items: []api.TableSnapshot{}}
	if err := o.requireDatabase(ctx, db); err != nil {
		return out, err
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return out, err
	}
	var rows []tableSnapshotRow
	err = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		q, err := tx.Query(ctx, `SELECT `+tableSnapshotColumns+` FROM kingres_cp.table_snapshot WHERE database_name = $1 AND schema_name = $2 AND table_name = $3 ORDER BY id DESC LIMIT 50`, db, schema, table)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			r, err := scanTableSnapshot(q)
			if err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return q.Err()
	})
	if err != nil {
		return out, err
	}
	o.withLiveState(ctx, db, schema, table, rows)
	for _, r := range rows {
		out.Items = append(out.Items, r.TableSnapshot)
	}
	out.Limits, err = o.tableSnapshotLimits(ctx, db, schema, table, s)
	return out, err
}

func (o *Ops) tableSnapshotRow(ctx context.Context, db, schema, table string, id int64) (tableSnapshotRow, error) {
	var r tableSnapshotRow
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var err error
		r, err = scanTableSnapshot(tx.QueryRow(ctx, `SELECT `+tableSnapshotColumns+` FROM kingres_cp.table_snapshot WHERE id = $1 AND database_name = $2 AND schema_name = $3 AND table_name = $4`, id, db, schema, table))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return r, problem.New(problem.NotFound, "The snapshot does not exist.")
	}
	return r, err
}

// GetTableSnapshot is getTableSnapshot.
func (o *Ops) GetTableSnapshot(ctx context.Context, db, schema, table string, id int64) (api.TableSnapshot, error) {
	r, err := o.tableSnapshotRow(ctx, db, schema, table, id)
	if err != nil {
		return api.TableSnapshot{}, err
	}
	if err := o.requireDatabase(ctx, db); err != nil {
		return api.TableSnapshot{}, err
	}
	rows := []tableSnapshotRow{r}
	o.withLiveState(ctx, db, schema, table, rows)
	return rows[0].TableSnapshot, nil
}

// UpdateTableSnapshot is updateTableSnapshot: the label, the note and the expiry only.
func (o *Ops) UpdateTableSnapshot(ctx context.Context, db, schema, table string, id int64, u clonesnap.SnapshotUpdate) (api.TableSnapshot, error) {
	var bad []problem.FieldError
	if u.Label != nil && len([]rune(*u.Label)) > clonesnap.SnapshotMaxLabel {
		bad = append(bad, field("/label", fmt.Sprintf("must be at most %d characters", clonesnap.SnapshotMaxLabel), "invalid"))
	}
	if u.Note != nil && len([]rune(*u.Note)) > clonesnap.SnapshotMaxNote {
		bad = append(bad, field("/note", fmt.Sprintf("must be at most %d characters", clonesnap.SnapshotMaxNote), "invalid"))
	}
	var expires *time.Time
	if u.ExpiresSet && u.ExpiresAt != nil {
		t, err := time.Parse(time.RFC3339, *u.ExpiresAt)
		if err != nil {
			bad = append(bad, field("/expiresAt", "must be a time in RFC 3339 or null", "invalid"))
		} else {
			expires = &t
		}
	}
	if u.Label == nil && u.Note == nil && !u.ExpiresSet {
		bad = append(bad, field("/", "at least one of label, note and expiresAt is required", "required"))
	}
	if len(bad) > 0 {
		return api.TableSnapshot{}, problem.Validation("The request is invalid.", bad...)
	}
	if _, err := o.tableSnapshotRow(ctx, db, schema, table, id); err != nil {
		return api.TableSnapshot{}, err
	}
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.table_snapshot SET label = coalesce($5, label), note = coalesce($6, note),
			expires_at = CASE WHEN $7::boolean THEN $8::timestamptz ELSE expires_at END WHERE id = $1 AND database_name = $2 AND schema_name = $3 AND table_name = $4`,
			id, db, schema, table, u.Label, u.Note, u.ExpiresSet, expires)
		return err
	})
	if err != nil {
		return api.TableSnapshot{}, err
	}
	return o.GetTableSnapshot(ctx, db, schema, table, id)
}

// ---------------------------------------------------------------- the delete

// DeleteTableSnapshot is deleteTableSnapshot: allowed with the part off, confirmed with the label (or the id when there is none).
func (o *Ops) DeleteTableSnapshot(ctx context.Context, db, schema, table string, id int64, confirm, actor string) (task.Task, error) {
	snap, err := o.tableSnapshotRow(ctx, db, schema, table, id)
	if err != nil {
		return task.Task{}, err
	}
	want := snap.Label
	if want == "" {
		want = strconv.FormatInt(id, 10)
	}
	if confirm != want && confirm != strconv.FormatInt(id, 10) {
		return task.Task{}, problem.Validation("The request is invalid.", field("confirm", "must be the label of the snapshot, or its id when it has none", "invalid"))
	}
	if snap.State == clonesnap.SnapshotCreating && snap.TaskID != nil {
		if active, err := o.taskIsActive(ctx, *snap.TaskID); err == nil && active {
			return task.Task{}, problem.New(problem.DatabaseTaskRunning, fmt.Sprintf("Task %d is still making the snapshot; cancel it first.", *snap.TaskID))
		}
	}
	return o.startTableSnapshotDelete(ctx, id, actor)
}

func (o *Ops) startTableSnapshotDelete(ctx context.Context, id int64, actor string) (task.Task, error) {
	return o.StartTask(ctx, KindTableSnapshotDelete, "snapshot", "table:"+strconv.FormatInt(id, 10), tableSnapDeleteInput{Snapshot: id, Actor: actor}, actor)
}

func (o *Ops) tsDelCheck(ctx context.Context, env *task.Env) error {
	in, err := inputOf[tableSnapDeleteInput](env.Task)
	if err != nil || in.Snapshot < 1 {
		return closureErr(problem.ValidationFailed, false, "the task input names no snapshot")
	}
	var n int64
	if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.table_snapshot SET state = 'deleting' WHERE id = $1`, in.Snapshot)
		n = tag.RowsAffected()
		return err
	}); err != nil {
		return err
	}
	if n == 0 {
		return closureErr(problem.NotFound, false, "the snapshot %d does not exist", in.Snapshot)
	}
	return nil
}

func (o *Ops) tsDelDrop(ctx context.Context, env *task.Env) error {
	in, err := inputOf[tableSnapDeleteInput](env.Task)
	if err != nil {
		return err
	}
	var db, name string
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT database_name, snapshot_table FROM kingres_cp.table_snapshot WHERE id = $1`, in.Snapshot).Scan(&db, &name)
	}); err != nil {
		return err
	}
	if err := o.dropSnapshotTable(ctx, db, name); err != nil {
		return err
	}
	return env.SetDetail(ctx, "dropped "+SnapshotSchema+"."+name)
}

func (o *Ops) tsDelRecord(ctx context.Context, env *task.Env) error {
	in, err := inputOf[tableSnapDeleteInput](env.Task)
	if err != nil {
		return err
	}
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.table_snapshot WHERE id = $1`, in.Snapshot)
		return err
	})
}

// ---------------------------------------------------------------- the expiry (14.5) and the reconcile (13.3 step 10)

// ExpireTableSnapshots is the part of the expiry job (12.4) that deletes a snapshot of a table that an administrator gave a date that has passed: at most one per tick, only
// while the part is on, never one without a date, never while a layout task, a failover or a closure is unfinished. It returns the id of the snapshot it started to delete, or 0.
func (o *Ops) ExpireTableSnapshots(ctx context.Context, now time.Time) (int64, error) {
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil || !s.TableSnapshots.Enabled {
		return 0, err
	}
	var id int64
	var dbName string
	err = o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT id, database_name FROM kingres_cp.table_snapshot WHERE expires_at IS NOT NULL AND expires_at <= $1 AND state IN ('ready', 'failed')
			ORDER BY expires_at, id LIMIT 1`, now).Scan(&id, &dbName)
		if errors.Is(err, pgx.ErrNoRows) {
			id = 0
			return nil
		}
		return err
	})
	if err != nil || id == 0 {
		return 0, err
	}
	if blockers, err := o.closureBlockers(ctx, 0, true); err != nil || len(blockers) > 0 {
		return 0, err
	}
	if recs, err := o.listClosures(ctx); err != nil || len(recs) > 0 {
		return 0, err
	}
	t, err := o.startTableSnapshotDelete(ctx, id, "system")
	if err != nil {
		var p *problem.Problem
		if errors.As(err, &p) {
			return 0, nil // the exclusion says wait
		}
		return 0, err
	}
	o.auditEnd(ctx, "deleteTableSnapshot", "database", dbName, "system", t.ID, true, map[string]any{"database": dbName, "snapshot": id, "reason": "expired", "phase": "started"})
	return id, nil
}

// ReconcileTableSnapshots rebuilds the rows of the table snapshots of a database from what the database holds (14.2, 13.3 step 10): after a going back, the tables of the
// schema kingres_snapshot are those of the database that took the name, so the rows of snapshots that are not in it are removed and the rows of those that are in it and have
// none are made from their comments. A table of the schema that was not finished (no time in its comment) is a leftover and is dropped. Every part is idempotent.
func (o *Ops) ReconcileTableSnapshots(ctx context.Context, db string) (kept, added, removed int, err error) {
	found := map[int64]snapshotComment{}
	names := map[int64]string{}
	var leftovers []string
	err = o.asService(ctx, db, func(tx pgx.Tx) error {
		var there bool
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.to_regnamespace($1::pg_catalog.text) IS NOT NULL`, SnapshotSchema).Scan(&there); err != nil || !there {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT c.relname::pg_catalog.text, coalesce(pg_catalog.obj_description(c.oid, 'pg_class'), '') FROM pg_catalog.pg_class c
			WHERE c.relnamespace = $1::pg_catalog.text::pg_catalog.regnamespace AND c.relkind = 'r' ORDER BY c.oid`, SnapshotSchema)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name, comment string
			if err := rows.Scan(&name, &comment); err != nil {
				return err
			}
			var d snapshotComment
			if json.Unmarshal([]byte(comment), &d) != nil || d.ID < 1 || d.TakenAt == nil || !strings.HasPrefix(name, "t"+strconv.FormatInt(d.ID, 10)+"_") {
				leftovers = append(leftovers, name)
				continue
			}
			found[d.ID], names[d.ID] = d, name
		}
		return rows.Err()
	})
	if err != nil {
		return 0, 0, 0, err
	}
	for _, name := range leftovers {
		if err := o.dropSnapshotTable(ctx, db, name); err != nil {
			return 0, 0, 0, err
		}
	}
	err = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		have := map[int64]bool{}
		rows, err := tx.Query(ctx, `SELECT id FROM kingres_cp.table_snapshot WHERE database_name = $1`, db)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			have[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for id := range have {
			if _, ok := found[id]; ok {
				kept++
				if _, err := tx.Exec(ctx, `UPDATE kingres_cp.table_snapshot SET state = 'ready' WHERE id = $1 AND state IN ('creating', 'deleting')`, id); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.table_snapshot WHERE id = $1`, id); err != nil {
				return err
			}
			removed++
		}
		for id, d := range found {
			if have[id] {
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO kingres_cp.table_snapshot (id, database_name, schema_name, table_name, label, state, table_class, snapshot_table, rows_total, bytes_total, signature, bound_table_oid, taken_at, taken_by, expires_at, note) OVERRIDING SYSTEM VALUE
				VALUES ($1, $2, $3, $4, $5, 'ready', $6, $7, $8, $9, $10, $11::pg_catalog.oid, $12, $13, $14, $15)`,
				id, db, d.Schema, d.Table, d.Label, d.Class, names[id], d.Rows, d.Bytes, d.Signature, d.BoundOid, d.TakenAt, d.TakenBy, d.ExpiresAt, d.Note); err != nil {
				return err
			}
			added++
		}
		return nil
	})
	return kept, added, removed, err
}

// ---------------------------------------------------------------- the console operations that a snapshot refuses (14.5)

// structureKinds are the task kinds that change the structure or the distribution of a table: a colocated snapshot would be a member of the table's group and a going back needs
// the same structure, so they are refused while the table has snapshots.
var structureKinds = map[string]bool{"table.distribute": true, "table.undistribute": true, "table.alter": true, "table.partition": true, "table.setStorage": true}

// refuseWhileTableSnapshots is the refusal of 14.5: 409 table_has_snapshots naming the snapshots, for the table of the subject. A snapshot that failed or is being deleted does not hold a
// table.
func (o *Ops) refuseWhileTableSnapshots(ctx context.Context, kind, subjType, subjID string) error {
	if !structureKinds[kind] || subjType != "table" {
		return nil
	}
	db, rest, ok := strings.Cut(subjID, "/")
	if !ok {
		return nil
	}
	var ids []int64
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM kingres_cp.table_snapshot WHERE database_name = $1 AND schema_name || '.' || table_name = $2 AND state NOT IN ('failed', 'deleting') ORDER BY id`, db, rest)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil || len(ids) == 0 {
		return err
	}
	list := make([]string, len(ids))
	for i, id := range ids {
		list[i] = strconv.FormatInt(id, 10)
	}
	return problem.New(problem.TableHasSnapshots, fmt.Sprintf("The table has snapshots (%s): a snapshot is a copy with the structure the table has now, and this operation changes it. Delete the snapshots first.", strings.Join(list, ", ")))
}

// ---------------------------------------------------------------- the opt-in of the structure operations (14.5, choice 75)

type deleteSnapshotsKey struct{}

// WithDeleteSnapshots marks the context of a request that asked for deleteSnapshots: StartTask then deletes the snapshots of the table that a structure operation would refuse
// to run beside, instead of refusing, and starts the operation.
func WithDeleteSnapshots(ctx context.Context, on bool) context.Context {
	if !on {
		return ctx
	}
	return context.WithValue(ctx, deleteSnapshotsKey{}, true)
}

func deleteSnapshotsAsked(ctx context.Context) bool {
	on, _ := ctx.Value(deleteSnapshotsKey{}).(bool)
	return on
}

// deleteTableSnapshotsFor deletes the snapshots that hold the table of the subject (a snapshot that failed or is being deleted does not hold it): the snapshot table is dropped and
// the row removed, one snapshot at a time, each with its audit event. A snapshot that is still being made is not deleted: the administrator cancels its task first. It returns the
// number of snapshots it deleted.
func (o *Ops) deleteTableSnapshotsFor(ctx context.Context, kind, subjType, subjID, actor string) (int, error) {
	if !structureKinds[kind] || subjType != "table" {
		return 0, nil
	}
	db, rest, ok := strings.Cut(subjID, "/")
	if !ok {
		return 0, nil
	}
	type held struct {
		id    int64
		state string
		task  *int64
		name  string
	}
	var list []held
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, state, task_id, snapshot_table FROM kingres_cp.table_snapshot WHERE database_name = $1 AND schema_name || '.' || table_name = $2 AND state NOT IN ('failed', 'deleting') ORDER BY id`, db, rest)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h held
			if err := rows.Scan(&h.id, &h.state, &h.task, &h.name); err != nil {
				return err
			}
			list = append(list, h)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	for _, h := range list {
		if h.state == clonesnap.SnapshotCreating && h.task != nil {
			if active, err := o.taskIsActive(ctx, *h.task); err == nil && active {
				return 0, problem.New(problem.TableHasSnapshots, fmt.Sprintf("Task %d is still making snapshot %d of the table: cancel it first.", *h.task, h.id))
			}
		}
	}
	n := 0
	for _, h := range list {
		if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE kingres_cp.table_snapshot SET state = 'deleting' WHERE id = $1`, h.id)
			return err
		}); err != nil {
			return n, err
		}
		if err := o.dropSnapshotTable(ctx, db, h.name); err != nil {
			return n, err
		}
		if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.table_snapshot WHERE id = $1`, h.id)
			return err
		}); err != nil {
			return n, err
		}
		n++
		o.auditEnd(ctx, "deleteTableSnapshot", "table", subjID, actor, 0, true, map[string]any{"database": db, "table": rest, "snapshot": h.id, "reason": "deleteSnapshots of " + kind})
	}
	return n, nil
}
