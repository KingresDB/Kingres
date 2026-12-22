// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

// The migration assessment (issue 115, ADR 0087, design migration-assessment-issue115.md): one read-only report for a set of proposed distribution keys
// and planned statements. The blockers are the lines of kingres.table_change_report for each table (the code the real change runs), grouped by table and
// object and explained; foreign keys between proposed tables are judged as a set; alternatives say what keeps a guarantee and what weakens one; planned
// statements are classified by the static check of assess_sql.go. Nothing is changed and nothing is run.

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// Limits of one request.
const (
	assessMaxTables     = 50
	assessMaxStatements = 500
	assessMaxStatement  = 64 << 10
	// the statements of one request together, and the names they ask the catalog about: a request over a limit is refused with 422, never cut
	assessMaxTotalBytes = 512 << 10
	assessMaxNames      = 5000
	// a table of at most this many estimated rows is offered as a reference table when its unique keys do not allow a distribution column
	assessReferenceRows = 1_000_000
)

// assessUnique is a unique index (or the index of a primary key or unique constraint) of a table.
type assessUnique struct {
	Name       string
	Columns    []string
	Primary    bool
	Partial    bool
	Expression bool
}

// assessTable is what the catalog says of a table the request or a statement names.
type assessTable struct {
	Exists      bool
	Kind        string // the relkind
	Distributed bool
	Reference   bool
	DistColumn  string
	Columns     []string
	Uniques     []assessUnique
	Rows, Bytes *int64 // nil: not known (a table that was never analyzed has no estimate)
	// ColTypes is the type and collation of each column (by name), to compare the columns of two tables that must colocate.
	ColTypes map[string]string
	// IndexOf is set when the name is an index: the table it belongs to.
	IndexOf *tableKey
	// ParentOf is set when the relation is a partition: the table it belongs to; ParentDist says that table is distributed already.
	ParentOf   *tableKey
	ParentDist bool
}

// assessCatalog is the read of the catalogs for the assessment.
type assessCatalog struct {
	Tables map[tableKey]assessTable
	// DistSchemas are the schemas that hold a distributed table now.
	DistSchemas []string
	// Edges are the foreign keys between two tables of the proposed set.
	Edges []relEdge
}

// assessBackend is the database side of the assessment besides tableBackend.Report; a test supplies its own.
type assessBackend interface {
	// AssessCatalog reads the proposed tables (with columns and unique indexes), the other names (as tables or indexes) and the keys between the proposed tables.
	AssessCatalog(ctx context.Context, db string, proposed, names []tableKey) (assessCatalog, error)
}

// assessReport is the extension's report of one table.
type assessReport struct {
	Blockers, Warnings, Notes []api.TableBlocker
}

func (o *Ops) assessBackend() (assessBackend, error) {
	if ab, ok := o.backend().(assessBackend); ok {
		return ab, nil
	}
	return nil, problem.New(problem.UnsupportedOp, "This server cannot assess a distribution.")
}

// ---------------------------------------------------------------------------------------------------------------------------
// The request
// ---------------------------------------------------------------------------------------------------------------------------

func validateAssessment(db string, req api.DistributionAssessmentRequest) (props []api.AssessedTableProposal, defSchema string, err error) {
	if _, err := sqlx.NewIdent(db); err != nil {
		return nil, "", problem.New(problem.NotFound, "No such database.")
	}
	var errs []problem.FieldError
	if n := len(req.Tables); n < 1 || n > assessMaxTables {
		errs = append(errs, field("/tables", fmt.Sprintf("must hold 1 to %d tables", assessMaxTables), "length"))
	}
	total := 0
	for _, st := range req.Statements {
		total += len(st.SQL)
	}
	if total > assessMaxTotalBytes {
		errs = append(errs, field("/statements", fmt.Sprintf("must hold at most %d bytes of SQL in all", assessMaxTotalBytes), "length"))
	}
	if len(req.Statements) > assessMaxStatements {
		errs = append(errs, field("/statements", fmt.Sprintf("must hold at most %d statements", assessMaxStatements), "length"))
	}
	defSchema = req.DefaultSchema
	if defSchema == "" {
		defSchema = "public"
	}
	if _, err := sqlx.NewIdent(defSchema); err != nil {
		errs = append(errs, field("/defaultSchema", "is not a valid schema name", "pattern"))
	}
	seen := map[tableKey]bool{}
	for i, p := range req.Tables {
		at := fmt.Sprintf("/tables/%d", i)
		if _, err := sqlx.QualifiedIdent(p.Schema, p.Table); err != nil {
			errs = append(errs, field(at, "is not a valid table reference", "pattern"))
			continue
		}
		k := tableKey{p.Schema, p.Table}
		if seen[k] {
			errs = append(errs, field(at, fmt.Sprintf("%s is named twice", k), "duplicate"))
		}
		seen[k] = true
		switch p.Method {
		case "", "hash":
			p.Method = "hash"
			if p.DistributionColumn == "" {
				errs = append(errs, field(at+"/distributionColumn", "is required for method hash", "required"))
			} else if _, err := sqlx.NewIdent(p.DistributionColumn); err != nil {
				errs = append(errs, field(at+"/distributionColumn", "is not a valid column name", "pattern"))
			}
		case "reference":
			if p.DistributionColumn != "" || p.BucketCount != nil || p.ColocateWith != nil {
				errs = append(errs, field(at, "a reference table takes no distribution column, bucket count or colocation", "forbidden"))
			}
		default:
			errs = append(errs, field(at+"/method", "is not hash or reference", "enum"))
		}
		if p.BucketCount != nil && (*p.BucketCount < 1 || *p.BucketCount > 4096) {
			errs = append(errs, field(at+"/bucketCount", "must be 1 to 4096", "range"))
		}
		if p.ColocateWith != nil {
			if _, err := sqlx.QualifiedIdent(p.ColocateWith.Schema, p.ColocateWith.Table); err != nil {
				errs = append(errs, field(at+"/colocateWith", "is not a valid table reference", "pattern"))
			}
		}
		props = append(props, p)
	}
	for i, s := range req.Statements {
		if strings.TrimSpace(s.SQL) == "" {
			errs = append(errs, field(fmt.Sprintf("/statements/%d/sql", i), "is required", "required"))
		} else if len(s.SQL) > assessMaxStatement {
			errs = append(errs, field(fmt.Sprintf("/statements/%d/sql", i), fmt.Sprintf("must be at most %d bytes", assessMaxStatement), "length"))
		}
	}
	if len(errs) > 0 {
		return nil, "", problem.Validation("The assessment request is invalid.", errs...)
	}
	sort.SliceStable(props, func(i, j int) bool {
		if props[i].Schema != props[j].Schema {
			return props[i].Schema < props[j].Schema
		}
		return props[i].Table < props[j].Table
	})
	return props, defSchema, nil
}

// collectScope records the names the classifier asks for; it answers "not in scope".
type collectScope struct{ names map[tableKey]bool }

func (c *collectScope) table(k tableKey) scopeEntry { c.names[k] = true; return scopeEntry{} }
func (c *collectScope) index(k tableKey) (tableKey, bool) {
	c.names[k] = true
	return tableKey{}, false
}

// ambiguous records a bare name: the catalog read looks it up in every schema that holds a distributed table (the key has an empty schema)
func (c *collectScope) ambiguous(table, _ string) []string {
	c.names[tableKey{"", table}] = true
	return nil
}
func (c *collectScope) created(tableKey, tableKey) {}

// plannedScope is the state after the migration: a proposed table is distributed as proposed, a table that is distributed stays as it is.
type plannedScope struct {
	cat     assessCatalog
	propose map[tableKey]api.AssessedTableProposal
	schemas map[string]bool       // schemas that hold a table in scope
	made    map[tableKey]tableKey // indexes that earlier statements of the request create, with their table
}

func newPlannedScope(cat assessCatalog, props []api.AssessedTableProposal) *plannedScope {
	s := &plannedScope{cat: cat, propose: map[tableKey]api.AssessedTableProposal{}, schemas: map[string]bool{}, made: map[tableKey]tableKey{}}
	for _, p := range props {
		s.propose[tableKey{p.Schema, p.Table}] = p
	}
	for _, n := range cat.DistSchemas {
		s.schemas[n] = true
	}
	for k, t := range cat.Tables {
		if e := s.table(k); e.InScope && t.Exists {
			s.schemas[k.Schema] = true
		}
	}
	return s
}

func (s *plannedScope) table(k tableKey) scopeEntry {
	if k.Table == "*" {
		return scopeEntry{InScope: s.schemas[k.Schema]}
	}
	t := s.cat.Tables[k]
	var e scopeEntry
	switch {
	case t.Distributed:
		e = scopeEntry{Exists: t.Exists, InScope: true, Reference: t.Reference, Column: t.DistColumn}
	default:
		if p, ok := s.propose[k]; ok && t.Exists {
			e = scopeEntry{Exists: true, InScope: true, Reference: p.Method == "reference", Column: p.DistributionColumn}
		} else {
			e = scopeEntry{Exists: t.Exists}
		}
	}
	// a partition of a table in scope: the catalog says the parent, and the parent is in scope when it is distributed or proposed
	if t.ParentOf != nil {
		if _, prop := s.propose[*t.ParentOf]; prop || t.ParentDist {
			e.Exists, e.InScope = true, true
			e.PartitionOf = t.ParentOf
		}
	}
	return e
}

func (s *plannedScope) index(k tableKey) (tableKey, bool) {
	if t, ok := s.cat.Tables[k]; ok && t.IndexOf != nil {
		return *t.IndexOf, true
	}
	if t, ok := s.made[k]; ok {
		return t, true
	}
	return tableKey{}, false
}

// ambiguous lists the schemas, other than the default one, that hold a table of this name that is in scope, when the table of that name in the default schema is
// not (a name without a schema is read in the schema the request names; the server may read it elsewhere through its search path).
func (s *plannedScope) ambiguous(table, defSchema string) []string {
	if s.table(tableKey{defSchema, table}).InScope {
		return nil
	}
	seen := map[string]bool{}
	for k := range s.propose {
		if k.Table == table && k.Schema != defSchema && s.cat.Tables[k].Exists {
			seen[k.Schema] = true
		}
	}
	for k, t := range s.cat.Tables {
		if k.Table == table && k.Schema != defSchema && t.Exists && t.Distributed {
			seen[k.Schema] = true
		}
	}
	var out []string
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (s *plannedScope) created(index, table tableKey) { s.made[index] = table }

// AssessDistribution answers assessDistribution.
func (o *Ops) AssessDistribution(ctx context.Context, db string, req api.DistributionAssessmentRequest) (api.DistributionAssessment, error) {
	props, defSchema, err := validateAssessment(db, req)
	if err != nil {
		return api.DistributionAssessment{}, err
	}
	ab, err := o.assessBackend()
	if err != nil {
		return api.DistributionAssessment{}, err
	}
	// first pass over the statements: which names do they ask about
	col := &collectScope{names: map[tableKey]bool{}}
	for _, s := range req.Statements {
		if err := ctx.Err(); err != nil {
			return api.DistributionAssessment{}, wrap(err)
		}
		classifyStatementText(s.SQL, defSchema, col)
	}
	proposed := make([]tableKey, 0, len(props))
	pset := map[tableKey]bool{}
	for _, p := range props {
		k := tableKey{p.Schema, p.Table}
		proposed = append(proposed, k)
		pset[k] = true
	}
	var names []tableKey
	for k := range col.names {
		if !pset[k] && k.Table != "*" {
			names = append(names, k)
		}
	}
	sort.Slice(names, func(i, j int) bool { return names[i].String() < names[j].String() })
	if len(names) > assessMaxNames {
		return api.DistributionAssessment{}, problem.Validation("The assessment request is invalid.",
			field("/statements", fmt.Sprintf("name more than %d tables and indexes; split the migration into smaller requests", assessMaxNames), "length"))
	}
	cat, err := ab.AssessCatalog(ctx, db, proposed, names)
	if err != nil {
		return api.DistributionAssessment{}, wrap(err)
	}
	// the report of the extension for each table that exists and is not distributed
	reports := map[tableKey]assessReport{}
	b := o.backend()
	for _, p := range props {
		if err := ctx.Err(); err != nil {
			return api.DistributionAssessment{}, wrap(err)
		}
		k := tableKey{p.Schema, p.Table}
		t := cat.Tables[k]
		if !t.Exists || t.Distributed {
			continue
		}
		q := tableParams{V: 2, Op: "distribute", Method: p.Method, Database: db, Schema: p.Schema, Table: p.Table, Column: p.DistributionColumn}
		if p.BucketCount != nil {
			q.BucketCount = *p.BucketCount
		}
		if p.ColocateWith != nil && !pset[tableKey{p.ColocateWith.Schema, p.ColocateWith.Table}] {
			q.ColocSchema, q.ColocTable = p.ColocateWith.Schema, p.ColocateWith.Table
		}
		bl, wa, no, err := b.Report(ctx, q)
		if err != nil {
			return api.DistributionAssessment{}, wrap(err)
		}
		reports[k] = assessReport{bl, wa, no}
	}
	scope := newPlannedScope(cat, props)
	results := make([]stmtResult, len(req.Statements))
	for i, s := range req.Statements {
		if err := ctx.Err(); err != nil {
			return api.DistributionAssessment{}, wrap(err)
		}
		results[i] = classifyStatementText(s.SQL, defSchema, scope)
	}
	return buildAssessment(db, defSchema, props, cat, reports, req.Statements, results), nil
}

// ---------------------------------------------------------------------------------------------------------------------------
// The report (pure)
// ---------------------------------------------------------------------------------------------------------------------------

// reviewCodes are the findings that say the check could not decide: they keep the verdict from ready.
var reviewCodes = map[string]bool{"foreign_key_colocation_unknown": true, "distribution_differs": true}

var severityOrder = map[string]int{"blocker": 0, "warning": 1, "note": 2}

// findingProtects: what a finding protects, the guarantee that a fix which only silences it would weaken.
var findingProtects = map[string][]string{
	"unique_without_distribution_column":  {"uniqueness"},
	"deferrable_unique":                   {"uniqueness"},
	"unique_through_access_method":        {"uniqueness"},
	"row_level_security":                  {"accessControl"},
	"foreign_key_not_distribution_column": {"referentialIntegrity"},
	"foreign_key_colocation":              {"referentialIntegrity"},
	"foreign_key_other_group":             {"referentialIntegrity"},
	"foreign_key_colocation_unknown":      {"referentialIntegrity"},
	"foreign_key_plain_table":             {"referentialIntegrity"},
	"referenced_by_plain_table":           {"referentialIntegrity"},
	"foreign_key_linked":                  {"referentialIntegrity"},
	"foreign_key_columns_misaligned":      {"referentialIntegrity"},
	"referenced_by_distributed_table":     {"referentialIntegrity"},
}

// nextSteps is the advice for a code (a code that is not here has none: clients tolerate codes they do not know).
var nextSteps = map[string]string{
	"unique_without_distribution_column":  "Choose a distribution column that is part of every unique key, make the table a reference table if it is small, or add the distribution column to the key (this weakens uniqueness and needs a manual review).",
	"deferrable_unique":                   "Make the unique constraint not deferrable (the groups cannot defer it together).",
	"unique_through_access_method":        "Use a unique key of the default index access method.",
	"exclusion_constraint":                "Leave the exclusion constraint out or enforce it in the application; it cannot be enforced across groups.",
	"row_level_security":                  "Keep the table out of the migration, or drop the policies and filter in the application or in a view (this weakens access control and needs a manual review).",
	"trigger":                             "Move the logic to the application or to a table that is not distributed, or drop the trigger and recreate its effect afterwards.",
	"rule":                                "Replace the rule with a view or with application logic.",
	"partitioned_table":                   "Distribute the parent table (a partition cannot be distributed on its own); a user-partitioned table is supported with one level of RANGE or LIST partitions.",
	"subpartitioned":                      "Use one level of partitions.",
	"inheritance":                         "Remove the inheritance (an inheriting table cannot be distributed).",
	"ledger_table":                        "Keep the ledger table out of the migration: a ledger table cannot be a distributed table (limitations.md).",
	"foreign_key_not_distribution_column": "Make the foreign key include the distribution column on both sides, or drop the key (this weakens referential integrity and needs a manual review).",
	"foreign_key_colocation":              "Distribute both tables in the same colocation group.",
	"foreign_key_plain_table":             "Distribute the two tables together in one request (relatedTables), or make the referenced table a reference table.",
	"referenced_by_plain_table":           "Distribute the two tables together in one request (relatedTables).",
	"foreign_key_other_group":             "Distribute the tables in the same colocation group.",
	"foreign_key_linked":                  "Distribute the linked tables together in one request (relatedTables).",
	"foreign_key_columns_misaligned":      "Use the distribution columns of both tables in the key, in the same position, or make the referenced table a reference table.",
	"referenced_by_distributed_table":     "Distribute the referencing tables together with this one.",
	"dependent_object":                    "Set dependentViews to recreate, or drop the dependent view before and create it again afterwards.",
	"already_distributed":                 "Nothing to do for this table.",
	"column_missing":                      "Name a column of the table.",
	"table_not_found":                     "Check the schema and the name of the table.",
	"enum_distribution_column":            "Use a column of another type as the distribution column.",
	"no_hash_support":                     "Use a column whose type has a hash operator class as the distribution column.",
	"temporary_or_unlogged":               "Only a permanent, logged table can be distributed.",
	"tablespace":                          "Move the table to the default tablespace first.",
	"not_on_map_group":                    "Run the assessment on a server of the map group.",
	"group_busy":                          "Wait for the running operation of the group to finish and assess again.",
	"node_unreachable":                    "Restore the unreachable node and assess again.",
	"distribute_together":                 "Send the tables that are linked by foreign keys, or that colocate with each other, in one distribute request with relatedTables.",
	"foreign_key_colocation_unknown":      "Name colocateWith on the tables of the key, or distribute them in one request with the same column type and bucket count, then assess again.",
	"foreign_key_set":                     "Distribute the tables of the key together in one request (relatedTables).",
	"distribution_differs":                "Change the distribution with kingres-cli table alter, or correct the proposal.",
}

func objectKind(code, object string, t tableKey, uniques []assessUnique) string {
	switch code {
	case "unique_without_distribution_column", "deferrable_unique", "unique_through_access_method":
		return "uniqueKey"
	case "exclusion_constraint", "check_not_valid":
		return "constraint"
	case "trigger", "split_after_triggers":
		return "trigger"
	case "rule":
		return "rule"
	case "row_level_security":
		return "policy"
	case "dependent_object":
		return "dependentObject"
	}
	if strings.HasPrefix(code, "foreign_key") || strings.HasPrefix(code, "referenced_by") {
		return "foreignKey"
	}
	for _, u := range uniques {
		if u.Name == object {
			return "uniqueKey"
		}
	}
	if object == t.String() || object == t.Table || object == "\""+t.Schema+"\".\""+t.Table+"\"" {
		return "table"
	}
	return "other"
}

func buildAssessment(db, defSchema string, props []api.AssessedTableProposal, cat assessCatalog, reports map[tableKey]assessReport,
	stmts []api.AssessedStatementInput, results []stmtResult) api.DistributionAssessment {
	out := api.DistributionAssessment{ReportVersion: api.AssessmentReportVersion, Database: db, DefaultSchema: defSchema, Tables: []api.AssessedTable{}, Statements: []api.AssessedStatement{}}
	pmap := map[tableKey]api.AssessedTableProposal{}
	for _, p := range props {
		pmap[tableKey{p.Schema, p.Table}] = p
	}
	// foreign keys between two proposed tables that are not distributed yet: judged as a set. A key is known by the table that has it and its name (two
	// tables may have keys of the same name).
	type fkKey struct {
		Table tableKey
		Name  string
	}
	setChild := map[fkKey]bool{}     // the key as seen from the table that has it
	setParent := map[fkKey]int{}     // the keys that refer to a table, by name: how many
	refToHash := map[tableKey]bool{} // the table has a key to a proposed hash table
	setFindings := map[tableKey][]api.Finding{}
	var groupKey func(k tableKey, depth int) string
	groupKey = func(k tableKey, depth int) string {
		p, ok := pmap[k]
		if !ok || p.Method != "hash" || depth > 8 {
			return ""
		}
		if p.ColocateWith != nil {
			ck := tableKey{p.ColocateWith.Schema, p.ColocateWith.Table}
			if _, in := pmap[ck]; in {
				return groupKey(ck, depth+1)
			}
			return "with:" + ck.String()
		}
		ct := cat.Tables[k].ColTypes[p.DistributionColumn]
		if ct == "" {
			return ""
		}
		bc := "default"
		if p.BucketCount != nil {
			bc = fmt.Sprint(*p.BucketCount)
		}
		return "auto:" + ct + "|" + bc
	}
	for _, e := range cat.Edges {
		if e.Child == e.Parent {
			continue
		}
		cp, ok1 := pmap[e.Child]
		pp, ok2 := pmap[e.Parent]
		if !ok1 || !ok2 || cat.Tables[e.Child].Distributed || cat.Tables[e.Parent].Distributed || !cat.Tables[e.Child].Exists || !cat.Tables[e.Parent].Exists {
			continue
		}
		setChild[fkKey{e.Child, e.Name}] = true
		setParent[fkKey{e.Parent, e.Name}]++
		if pp.Method == "hash" {
			refToHash[e.Child] = true
		}
		f := api.Finding{Object: e.Name, Protects: []string{}}
		switch {
		case pp.Method == "reference" && cp.Method != "reference":
			f.Severity, f.Code, f.Message = "note", "foreign_key_set", fmt.Sprintf("key %q of %s refers to the reference table %s: it can be kept", e.Name, e.Child, e.Parent)
		case pp.Method == "reference":
			f.Severity, f.Code, f.Message = "note", "foreign_key_set", fmt.Sprintf("key %q between the reference tables %s and %s can be kept", e.Name, e.Child, e.Parent)
		case cp.Method == "reference":
			f.Severity, f.Code, f.Message = "blocker", "foreign_key_columns_misaligned", fmt.Sprintf("key %q: the reference table %s cannot refer to the distributed table %s", e.Name, e.Child, e.Parent)
		default:
			aligned := false
			for i, c := range e.Cols {
				if c == cp.DistributionColumn && i < len(e.RefCols) && e.RefCols[i] == pp.DistributionColumn {
					aligned = true
				}
			}
			gc, gp := groupKey(e.Child, 0), groupKey(e.Parent, 0)
			switch {
			case !aligned:
				f.Severity, f.Code, f.Message = "blocker", "foreign_key_columns_misaligned",
					fmt.Sprintf("key %q does not join the distribution column %q of %s to the distribution column %q of %s", e.Name, cp.DistributionColumn, e.Child, pp.DistributionColumn, e.Parent)
			case gc == "" || gp == "":
				f.Severity, f.Code, f.Message = "warning", "foreign_key_colocation_unknown",
					fmt.Sprintf("key %q joins the distribution columns of %s and %s, but this check could not tell whether the two tables will be in one colocation group (the column types, the bucket counts and colocateWith decide)", e.Name, e.Child, e.Parent)
			case gc != gp:
				f.Severity, f.Code, f.Message = "blocker", "foreign_key_other_group",
					fmt.Sprintf("key %q joins %s and %s, which will be in different colocation groups (a different column type, collation or bucket count, or a different colocateWith)", e.Name, e.Child, e.Parent)
			default:
				f.Severity, f.Code, f.Message = "note", "foreign_key_set", fmt.Sprintf("key %q joins the distribution columns of %s and %s, which will be in one colocation group: it can be kept when the tables are distributed together", e.Name, e.Child, e.Parent)
			}
		}
		setFindings[e.Child] = append(setFindings[e.Child], f)
	}
	skipParent := map[fkKey]int{}
	for _, p := range props {
		k := tableKey{p.Schema, p.Table}
		t := cat.Tables[k]
		at := api.AssessedTable{Schema: p.Schema, Table: p.Table, Method: p.Method, EstimatedRows: t.Rows, SizeBytes: t.Bytes, Groups: []api.FindingGroup{}, Alternatives: []api.Alternative{}}
		if p.Method == "hash" {
			c := p.DistributionColumn
			at.DistributionColumn = &c
		}
		var fs []api.Finding
		add := func(sev, code, object, msg string) {
			f := api.Finding{Severity: sev, Code: code, Object: object, Message: msg, NextStep: nextSteps[code], Protects: []string{}}
			if pr := findingProtects[code]; sev == "blocker" && pr != nil {
				f.Protects = pr
			}
			fs = append(fs, f)
		}
		switch {
		case !t.Exists:
			at.Status = "notFound"
			add("blocker", "table_not_found", k.String(), fmt.Sprintf("table %s does not exist", k))
		case t.Distributed:
			at.Status = "alreadyDistributed"
			add("note", "already_distributed", k.String(), fmt.Sprintf("table %s is already distributed", k))
			if t.Reference != (p.Method == "reference") || (!t.Reference && t.DistColumn != p.DistributionColumn) {
				add("warning", "distribution_differs", k.String(), fmt.Sprintf("table %s is distributed differently from the proposal (now %s)", k, describeDistribution(t)))
			}
		default:
			r := reports[k]
			for _, l := range r.Blockers {
				if l.Code == "foreign_key_plain_table" && setChild[fkKey{k, l.Object}] {
					continue
				}
				if pk := (fkKey{k, l.Object}); l.Code == "referenced_by_plain_table" && skipParent[pk] < setParent[pk] {
					skipParent[pk]++
					continue
				}
				add("blocker", l.Code, l.Object, l.Message)
			}
			for _, l := range r.Warnings {
				add("warning", l.Code, l.Object, l.Message)
			}
			for _, l := range r.Notes {
				add("note", l.Code, l.Object, l.Message)
			}
			for _, f := range setFindings[k] {
				f.NextStep = nextSteps[f.Code]
				if pr := findingProtects[f.Code]; f.Severity == "blocker" && pr != nil {
					f.Protects = pr
				}
				fs = append(fs, f)
			}
			if p.ColocateWith != nil {
				if _, ok := pmap[tableKey{p.ColocateWith.Schema, p.ColocateWith.Table}]; ok {
					add("note", "distribute_together", k.String(), fmt.Sprintf("colocated with %s.%s, which is distributed in the same migration: send them in one request", p.ColocateWith.Schema, p.ColocateWith.Table))
				}
			}
			at.Status = "ready"
			for _, f := range fs {
				if f.Severity == "blocker" {
					at.Status = "blocked"
				}
			}
			at.Alternatives = alternativesFor(p, t, fs, refToHash[k])
		}
		at.Groups = groupFindings(k, fs, t.Uniques)
		out.Tables = append(out.Tables, at)
	}
	s := &out.Summary
	s.Tables = len(out.Tables)
	for _, t := range out.Tables {
		warn := false
		for _, g := range t.Groups {
			for _, f := range g.Findings {
				switch f.Severity {
				case "blocker":
					s.Blockers++
				case "warning":
					warn = true
				}
				if reviewCodes[f.Code] {
					s.FindingsToReview++
				}
			}
		}
		switch t.Status {
		case "ready":
			s.TablesReady++
		case "blocked", "notFound":
			s.TablesBlocked++
		}
		if warn {
			s.TablesWithWarnings++
		}
		for _, a := range t.Alternatives {
			if a.NeedsReview {
				s.WeakeningChanges++
			}
		}
	}
	for i, st := range stmts {
		r := results[i]
		as := api.AssessedStatement{Index: i, Verdict: r.Verdict, Code: r.Code, Message: r.Message, NextStep: r.Next}
		if st.ID != "" {
			id := st.ID
			as.ID = &id
		}
		if r.Table != nil {
			ts := r.Table.String()
			as.Table = &ts
		}
		out.Statements = append(out.Statements, as)
		switch r.Verdict {
		case verdictRefused:
			s.StatementsRefused++
		case verdictUnknown:
			s.StatementsToRehearse++
		}
	}
	s.Statements = len(stmts)
	// ready only when nothing is blocked, nothing is refused and nothing was left undecided: an unknown statement or finding never reads as ready
	out.Verdict = "ready"
	switch {
	case s.TablesBlocked > 0 || s.StatementsRefused > 0:
		out.Verdict = "needsChanges"
	case s.StatementsToRehearse > 0 || s.FindingsToReview > 0:
		out.Verdict = "needsReview"
	}
	return out
}

func describeDistribution(t assessTable) string {
	if t.Reference {
		return "a reference table"
	}
	return fmt.Sprintf("hash on %q", t.DistColumn)
}

// groupFindings groups the findings of a table by the object they are about, in a fixed order.
func groupFindings(k tableKey, fs []api.Finding, uniques []assessUnique) []api.FindingGroup {
	by := map[string]*api.FindingGroup{}
	var order []string
	for _, f := range fs {
		g := by[f.Object]
		if g == nil {
			g = &api.FindingGroup{Object: f.Object, ObjectKind: objectKind(f.Code, f.Object, k, uniques), Findings: []api.Finding{}}
			by[f.Object] = g
			order = append(order, f.Object)
		}
		g.Findings = append(g.Findings, f)
	}
	sort.Strings(order)
	out := make([]api.FindingGroup, 0, len(order))
	for _, o := range order {
		g := by[o]
		sort.SliceStable(g.Findings, func(i, j int) bool {
			a, b := g.Findings[i], g.Findings[j]
			if severityOrder[a.Severity] != severityOrder[b.Severity] {
				return severityOrder[a.Severity] < severityOrder[b.Severity]
			}
			return a.Code < b.Code
		})
		out = append(out, *g)
	}
	return out
}

// alternativesFor lists what clears the blockers of a table, the ones that keep every guarantee first.
func alternativesFor(p api.AssessedTableProposal, t assessTable, fs []api.Finding, refToHash bool) []api.Alternative {
	var keep, weak []api.Alternative
	var uniqueBlocked, rlsObjects, fkBlocked []string
	for _, f := range fs {
		if f.Severity != "blocker" {
			continue
		}
		switch f.Code {
		case "unique_without_distribution_column":
			uniqueBlocked = append(uniqueBlocked, f.Object)
		case "row_level_security":
			rlsObjects = append(rlsObjects, f.Object)
		case "foreign_key_not_distribution_column", "foreign_key_columns_misaligned":
			fkBlocked = append(fkBlocked, f.Object)
		}
	}
	sort.Strings(uniqueBlocked)
	sort.Strings(rlsObjects)
	sort.Strings(fkBlocked)
	if len(uniqueBlocked) > 0 {
		// the columns that are part of every unique key keep every unique key enforceable
		var common []string
		expr := false
		for i, u := range t.Uniques {
			if u.Expression {
				expr = true
			}
			if i == 0 {
				common = append(common, u.Columns...)
				continue
			}
			var next []string
			for _, c := range common {
				if containsStr(u.Columns, c) {
					next = append(next, c)
				}
			}
			common = next
		}
		if !expr && len(t.Uniques) > 0 {
			sort.Strings(common)
			for _, c := range common {
				if c == p.DistributionColumn {
					continue
				}
				c := c
				keep = append(keep, api.Alternative{Kind: "otherDistributionColumn", DistributionColumn: &c, Resolves: uniqueBlocked, PreservesGuarantees: true, Weakens: []string{},
					Description: fmt.Sprintf("distribute by %q: it is part of every unique key of the table, so every unique key stays enforced. Check first that the column is NOT NULL and has a hash operator class, and that the foreign keys that use the old column still join the distribution columns; the other blockers of the table, if any, stay (assess again with this column)", c)})
			}
		}
		const refCaveat = "Every write goes to every node in one distributed transaction and needs immutable constant expressions (no volatile defaults in the statements), and a reference table cannot refer to a distributed table"
		switch {
		case p.Method != "hash" || refToHash:
			// a reference table cannot refer to a hash table: no such offer
		case t.Rows == nil:
			keep = append(keep, api.Alternative{Kind: "referenceTable", Resolves: uniqueBlocked, PreservesGuarantees: false, Weakens: []string{}, NeedsReview: true,
				Description: "make the table a reference table if it is small: the size of the table is not known (it was never analyzed), so run ANALYZE and assess again. " + refCaveat})
		case *t.Rows <= assessReferenceRows:
			keep = append(keep, api.Alternative{Kind: "referenceTable", Resolves: uniqueBlocked, PreservesGuarantees: true, Weakens: []string{},
				Description: "make the table a reference table: every node holds a full copy, so every unique key stays enforced; it suits a small table that is read much more than it is written. " + refCaveat})
		}
		for _, name := range uniqueBlocked {
			weak = append(weak, api.Alternative{Kind: "extendUniqueKey", Resolves: []string{name}, PreservesGuarantees: false, Weakens: []string{"uniqueness"}, NeedsReview: true,
				Description: fmt.Sprintf("add the distribution column %q to the unique key %q: the key is then unique per value of that column only, so two values of it can hold the same key; the foreign keys of other tables that refer to this key must include the column too", p.DistributionColumn, name)})
		}
	}
	if len(rlsObjects) > 0 {
		keep = append(keep, api.Alternative{Kind: "keepOrdinary", Resolves: rlsObjects, PreservesGuarantees: true, Weakens: []string{},
			Description: "keep the table out of the migration: it stays an ordinary table with its policies"})
		weak = append(weak, api.Alternative{Kind: "dropPolicies", Resolves: rlsObjects, PreservesGuarantees: false, Weakens: []string{"accessControl"}, NeedsReview: true,
			Description: "drop the policies and filter in the application or in a view: the rows are then no longer protected by the database"})
	}
	if len(fkBlocked) > 0 {
		keep = append(keep, api.Alternative{Kind: "extendForeignKey", Resolves: fkBlocked, PreservesGuarantees: true, Weakens: []string{},
			Description: "make the key include the distribution columns of both tables, in the same position: the key stays enforced"})
		weak = append(weak, api.Alternative{Kind: "dropForeignKey", Resolves: fkBlocked, PreservesGuarantees: false, Weakens: []string{"referentialIntegrity"}, NeedsReview: true,
			Description: "drop the key and enforce it in the application: the database then accepts rows that refer to nothing"})
	}
	if len(keep)+len(weak) == 0 {
		return []api.Alternative{}
	}
	return append(keep, weak...)
}

// ---------------------------------------------------------------------------------------------------------------------------
// The database side
// ---------------------------------------------------------------------------------------------------------------------------

func splitKeys(ks []tableKey) (schemas, names []string) {
	for _, k := range ks {
		schemas, names = append(schemas, k.Schema), append(names, k.Table)
	}
	return schemas, names
}

func (b pgBackend) AssessCatalog(ctx context.Context, db string, proposed, others []tableKey) (assessCatalog, error) {
	cat := assessCatalog{Tables: map[tableKey]assessTable{}}
	err := b.with(ctx, db, func(c *pgx.Conn) error {
		// one read transaction: the facts of the tables and the keys come from one snapshot
		tx, err := c.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		rows, err := tx.Query(ctx, `
			SELECT DISTINCT n.nspname FROM kingres.dist_table d JOIN pg_catalog.pg_class c ON c.oid = d.relid JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			cat.DistSchemas = append(cat.DistSchemas, n)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		sort.Strings(cat.DistSchemas)
		// a bare name (empty schema) is looked up in every schema that holds a distributed table
		var expanded []tableKey
		for _, k := range others {
			if k.Schema != "" {
				expanded = append(expanded, k)
				continue
			}
			for _, sch := range cat.DistSchemas {
				expanded = append(expanded, tableKey{sch, k.Table})
			}
		}
		all := append(append([]tableKey{}, proposed...), expanded...)
		ss, ns := splitKeys(all)
		rows, err = tx.Query(ctx, `
			SELECT u.s, u.t, r.oid IS NOT NULL, coalesce(r.relkind::pg_catalog.text, ''), d.relid IS NOT NULL, coalesce(d.method, ''), coalesce(d.dist_column::pg_catalog.text, ''),
			       CASE WHEN r.oid IS NULL THEN NULL
			            WHEN r.relkind = 'p' THEN (SELECT CASE WHEN pg_catalog.bool_or(c2.reltuples < 0) THEN NULL ELSE pg_catalog.sum(c2.reltuples)::pg_catalog.int8 END
			                                         FROM pg_catalog.pg_inherits i2 JOIN pg_catalog.pg_class c2 ON c2.oid = i2.inhrelid WHERE i2.inhparent = r.oid)
			            WHEN r.reltuples < 0 THEN NULL ELSE r.reltuples::pg_catalog.int8 END,
			       CASE WHEN r.oid IS NULL OR r.relkind NOT IN ('r','p','m') THEN NULL
			            WHEN r.relkind = 'p' THEN (SELECT pg_catalog.sum(pg_catalog.pg_total_relation_size(i3.inhrelid))::pg_catalog.int8 FROM pg_catalog.pg_inherits i3 WHERE i3.inhparent = r.oid)
			            ELSE pg_catalog.pg_total_relation_size(r.oid) END,
			       os.nspname, oc.relname, qn.nspname, qc.relname, qd.relid IS NOT NULL
			  FROM ROWS FROM (pg_catalog.unnest($1::pg_catalog.text[]), pg_catalog.unnest($2::pg_catalog.text[])) AS u(s, t)
			  LEFT JOIN LATERAL (SELECT c.oid, c.relkind, c.reltuples FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			                      WHERE n.nspname = u.s AND c.relname = u.t AND c.relkind IN ('r','p','v','m','f','i','I')) r ON true
			  LEFT JOIN kingres.dist_table d ON d.relid = r.oid
			  LEFT JOIN pg_catalog.pg_index ix ON ix.indexrelid = r.oid
			  LEFT JOIN pg_catalog.pg_class oc ON oc.oid = ix.indrelid
			  LEFT JOIN pg_catalog.pg_namespace os ON os.oid = oc.relnamespace
			  LEFT JOIN pg_catalog.pg_inherits ih ON ih.inhrelid = r.oid AND r.relkind IN ('r','p')
			  LEFT JOIN pg_catalog.pg_class qc ON qc.oid = ih.inhparent
			  LEFT JOIN pg_catalog.pg_namespace qn ON qn.oid = qc.relnamespace
			  LEFT JOIN kingres.dist_table qd ON qd.relid = qc.oid`, ss, ns)
		if err != nil {
			return err
		}
		for rows.Next() {
			var k tableKey
			var t assessTable
			var method string
			var os, on, qs, qn *string
			if err := rows.Scan(&k.Schema, &k.Table, &t.Exists, &t.Kind, &t.Distributed, &method, &t.DistColumn, &t.Rows, &t.Bytes, &os, &on, &qs, &qn, &t.ParentDist); err != nil {
				rows.Close()
				return err
			}
			t.Reference = method == "reference"
			if qs != nil && qn != nil {
				pk := tableKey{*qs, *qn}
				t.ParentOf = &pk
			}
			if os != nil && on != nil && (t.Kind == "i" || t.Kind == "I") {
				ok := tableKey{*os, *on}
				t.IndexOf = &ok
			}
			cat.Tables[k] = t
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		ps, pn := splitKeys(proposed)
		rows, err = tx.Query(ctx, `
			SELECT n.nspname, c.relname, pg_catalog.array_agg(a.attname::pg_catalog.text ORDER BY a.attnum),
			       pg_catalog.array_agg(pg_catalog.format_type(a.atttypid, a.atttypmod) || '|' || a.attcollation::pg_catalog.text ORDER BY a.attnum)
			  FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid = a.attrelid JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			 WHERE a.attnum > 0 AND NOT a.attisdropped AND (n.nspname, c.relname) IN (SELECT * FROM ROWS FROM (pg_catalog.unnest($1::pg_catalog.text[]), pg_catalog.unnest($2::pg_catalog.text[])))
			 GROUP BY n.nspname, c.relname`, ps, pn)
		if err != nil {
			return err
		}
		for rows.Next() {
			var k tableKey
			var cols, types []string
			if err := rows.Scan(&k.Schema, &k.Table, &cols, &types); err != nil {
				rows.Close()
				return err
			}
			t := cat.Tables[k]
			t.Columns = cols
			t.ColTypes = map[string]string{}
			for i, c := range cols {
				if i < len(types) {
					t.ColTypes[c] = types[i]
				}
			}
			cat.Tables[k] = t
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `
			SELECT n.nspname, c.relname, ic.relname, ix.indisprimary, ix.indpred IS NOT NULL,
			       EXISTS (SELECT 1 FROM pg_catalog.unnest(ix.indkey::pg_catalog.int2[]) WITH ORDINALITY k(a, o) WHERE k.a = 0 AND k.o <= ix.indnkeyatts),
			       coalesce((SELECT pg_catalog.array_agg(a.attname::pg_catalog.text ORDER BY k.o) FROM pg_catalog.unnest(ix.indkey::pg_catalog.int2[]) WITH ORDINALITY k(a, o)
			                  JOIN pg_catalog.pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = k.a WHERE k.o <= ix.indnkeyatts AND k.a > 0), '{}')
			  FROM pg_catalog.pg_index ix JOIN pg_catalog.pg_class c ON c.oid = ix.indrelid JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			  JOIN pg_catalog.pg_class ic ON ic.oid = ix.indexrelid
			 WHERE ix.indisunique AND (n.nspname, c.relname) IN (SELECT * FROM ROWS FROM (pg_catalog.unnest($1::pg_catalog.text[]), pg_catalog.unnest($2::pg_catalog.text[])))
			 ORDER BY n.nspname, c.relname, ic.relname`, ps, pn)
		if err != nil {
			return err
		}
		for rows.Next() {
			var k tableKey
			var u assessUnique
			if err := rows.Scan(&k.Schema, &k.Table, &u.Name, &u.Primary, &u.Partial, &u.Expression, &u.Columns); err != nil {
				rows.Close()
				return err
			}
			t := cat.Tables[k]
			t.Uniques = append(t.Uniques, u)
			cat.Tables[k] = t
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `
			SELECT e.conname, n1.nspname, c1.relname, n2.nspname, c2.relname,
			       (SELECT pg_catalog.array_agg(a.attname::pg_catalog.text ORDER BY u.ord) FROM pg_catalog.unnest(e.conkey) WITH ORDINALITY u(attnum, ord)
			         JOIN pg_catalog.pg_attribute a ON a.attrelid = e.conrelid AND a.attnum = u.attnum),
			       (SELECT pg_catalog.array_agg(a.attname::pg_catalog.text ORDER BY u.ord) FROM pg_catalog.unnest(e.confkey) WITH ORDINALITY u(attnum, ord)
			         JOIN pg_catalog.pg_attribute a ON a.attrelid = e.confrelid AND a.attnum = u.attnum)
			  FROM pg_catalog.pg_constraint e
			  JOIN pg_catalog.pg_class c1 ON c1.oid = e.conrelid JOIN pg_catalog.pg_namespace n1 ON n1.oid = c1.relnamespace
			  JOIN pg_catalog.pg_class c2 ON c2.oid = e.confrelid JOIN pg_catalog.pg_namespace n2 ON n2.oid = c2.relnamespace
			 WHERE e.contype = 'f' AND e.conparentid = 0
			   AND (n1.nspname, c1.relname) IN (SELECT * FROM ROWS FROM (pg_catalog.unnest($1::pg_catalog.text[]), pg_catalog.unnest($2::pg_catalog.text[])))
			   AND (n2.nspname, c2.relname) IN (SELECT * FROM ROWS FROM (pg_catalog.unnest($1::pg_catalog.text[]), pg_catalog.unnest($2::pg_catalog.text[])))
			 ORDER BY n1.nspname, c1.relname, e.conname`, ps, pn)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e relEdge
			if err := rows.Scan(&e.Name, &e.Child.Schema, &e.Child.Table, &e.Parent.Schema, &e.Parent.Table, &e.Cols, &e.RefCols); err != nil {
				return err
			}
			cat.Edges = append(cat.Edges, e)
		}
		return rows.Err()
	})
	return cat, err
}
