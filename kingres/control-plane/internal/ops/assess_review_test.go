// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

// The cases of the independent review of the assessment (issue 115): a statement is judged against the state after the migration, an answer the check cannot
// give is unknown (never supported), and the verdict is never ready while something is unknown.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func reviewScope() *plannedScope {
	cat := assessCatalog{Tables: map[tableKey]assessTable{
		{"public", "wallets"}:       {Exists: true, Distributed: true, DistColumn: "customer_id"},
		{"public", "regions"}:       {Exists: true, Distributed: true, Reference: true},
		{"public", "orders"}:        {Exists: true},
		{"public", "plain"}:         {Exists: true},
		{"other", "plain"}:          {Exists: true},
		{"public", "plain_idx"}:     {Exists: true, Kind: "i", IndexOf: &tableKey{"public", "plain"}},
		{"public", "wbal"}:          {Exists: true, Kind: "i", IndexOf: &tableKey{"public", "wallets"}},
		{"public", "wbal2"}:         {Exists: true, Kind: "i", IndexOf: &tableKey{"public", "wallets"}},
		{"public", "wallets_b0001"}: {Exists: true, ParentOf: &tableKey{"public", "wallets"}, ParentDist: true},
		{"public", "wallets_2026"}:  {Exists: true, ParentOf: &tableKey{"public", "wallets"}, ParentDist: true},
		{"public", "orders_2026"}:   {Exists: true, ParentOf: &tableKey{"public", "orders"}},
		{"sales", "plain"}:          {Exists: true},
		{"sales", "wallets"}:        {Exists: true, Distributed: true, DistColumn: "id"},
	}, DistSchemas: []string{"public", "sales"}}
	props := []api.AssessedTableProposal{{Schema: "public", Table: "orders", Method: "hash", DistributionColumn: "id"}}
	return newPlannedScope(cat, props)
}

func TestReviewClassifier(t *testing.T) {
	cases := []struct{ sql, verdict, code string }{
		// high 1: a key from a table that is not part of the migration to a table that will be distributed
		{"ALTER TABLE plain ADD FOREIGN KEY (o) REFERENCES orders (id)", verdictRefused, "foreign_key_to_distributed"},
		{"ALTER TABLE plain ADD CONSTRAINT f FOREIGN KEY (o) REFERENCES wallets (customer_id)", verdictRefused, "foreign_key_to_distributed"},
		{"ALTER TABLE plain ADD COLUMN o int REFERENCES orders (id)", verdictRefused, "foreign_key_to_distributed"},
		{"ALTER TABLE plain ADD FOREIGN KEY (o) REFERENCES regions (id)", verdictNotAffected, "table_not_in_the_migration"},
		{"CREATE TABLE c (o int REFERENCES regions (id))", verdictNotAffected, "new_table_keys_to_reference_table"},
		{"CREATE TABLE c (o int REFERENCES orders (id))", verdictRefused, "foreign_key_to_distributed"},
		{"CREATE TABLE c (id int) INHERITS (plain, wallets)", verdictRefused, "partition_of_distributed"},
		// medium: every part of an ADD COLUMN counts
		{"ALTER TABLE wallets ADD COLUMN o int REFERENCES plain (id) DEFAULT now()", verdictRefused, "foreign_key_to_plain_table"},
		{"ALTER TABLE wallets ADD COLUMN o int DEFAULT now() REFERENCES regions (id)", verdictRefused, "add_column_default_not_constant"},
		{"ALTER TABLE wallets ADD COLUMN o int REFERENCES regions (id) GENERATED ALWAYS AS IDENTITY", verdictRefused, "add_column_identity"},
		{"ALTER TABLE wallets ADD COLUMN u int UNIQUE", verdictRefused, "unique_without_distribution_column"},
		{"ALTER TABLE wallets ADD COLUMN u int PRIMARY KEY", verdictRefused, "unique_without_distribution_column"},
		{"ALTER TABLE regions ADD COLUMN u int UNIQUE", verdictSupported, "add_column"},
		{"ALTER TABLE wallets ADD COLUMN u text DEFAULT 'x'", verdictSupported, "add_column"},
		{"ALTER TABLE wallets ADD COLUMN u mydomain DEFAULT 'x'", verdictUnknown, "add_column_default_text"},
		{"ALTER TABLE wallets ADD COLUMN u int4range DEFAULT '[1,2)'", verdictUnknown, "add_column_default_text"},
		{"ALTER TABLE wallets ADD COLUMN u text[] DEFAULT '{a}'", verdictUnknown, "add_column_default_text"},
		{"ALTER TABLE wallets ADD COLUMN u timestamptz DEFAULT '2026-01-01'", verdictUnknown, "add_column_default_text"},
		// medium: schema statements
		{"DROP SCHEMA sales CASCADE", verdictRefused, "schema_holds_distributed_table"},
		{"DROP SCHEMA sales", verdictRefused, "schema_holds_distributed_table"},
		{"ALTER TABLE wallets ADD COLUMN a int REFERENCES orders (id)", verdictRefused, "foreign_key_not_distribution_column"},
		{"GRANT SELECT ON ALL TABLES IN SCHEMA public TO app", verdictRefused, "grant_all_tables_in_schema"},
		{"REVOKE SELECT ON ALL TABLES IN SCHEMA public FROM app", verdictRefused, "grant_all_tables_in_schema"},
		{"DROP SCHEMA empty CASCADE", verdictNotAffected, "no_table_of_the_migration"},
		{"ALTER SCHEMA sales RENAME TO s2", verdictRefused, "schema_holds_distributed_table"},
		{"ALTER SCHEMA sales OWNER TO app", verdictNotAffected, "schema_not_renamed"},
		// medium: partitions
		{"ALTER TABLE wallets_b0001 ADD COLUMN a int", verdictRefused, "bucket_partition"},
		{"DROP TABLE wallets_2026", verdictUnknown, "user_partition"},
		{"CREATE INDEX i ON orders_2026 (a)", verdictUnknown, "user_partition"},
		// medium: names
		{"ALTER TABLE plain ADD COLUMN a int", verdictNotAffected, "table_not_in_the_migration"},
		{"ALTER TABLE wallets ADD COLUMN a text DEFAULT U&'d\\0061t'", verdictUnknown, "unicode_escape"},
		{"ALTER TABLE U&\"wall\\0065ts\" DROP COLUMN a", verdictUnknown, "unicode_escape"},
		{"ALTER TABLE wallets ADD COLUMN s text DEFAULT E'it\\'s; DROP TABLE wallets'", verdictSupported, "add_column"},
		// low
		{"DROP INDEX wbal, plain_idx", verdictRefused, "mixed_tables"},
		{"DROP INDEX wbal, wbal2", verdictSupported, "drop_index"},
		{"ALTER TABLE wallets RENAME TO " + strings.Repeat("a", 58), verdictRefused, "name_too_long"},
		{"ALTER TABLE wallets RENAME TO " + strings.Repeat("a", 57), verdictSupported, "rename_table"},
		{"ALTER TABLE wallets RENAME CONSTRAINT a TO b", verdictRefused, "rename_constraint"},
		{"COMMENT ON INDEX wbal IS 'x'", verdictUnknown, "comment_on_index"},
		{"COMMENT ON CONSTRAINT c ON wallets IS 'x'", verdictUnknown, "comment_on_constraint"},
		{"CREATE UNIQUE INDEX u ON wallets (ref)", verdictRefused, "unique_without_distribution_column"},
		{"CREATE UNIQUE INDEX u ON wallets (customer_id, ref)", verdictSupported, "create_index"},
		{"CREATE UNIQUE INDEX u ON wallets ((lower(ref)))", verdictRefused, "unique_without_distribution_column"},
		{"DELETE FROM wallets", verdictNotDDL, "not_ddl"},
	}
	for _, c := range cases {
		r := classifyStatementText(c.sql, "public", reviewScope())
		if r.Verdict != c.verdict || r.Code != c.code {
			t.Errorf("%.70q: got %s/%s (%s), want %s/%s", c.sql, r.Verdict, r.Code, r.Message, c.verdict, c.code)
		}
	}
}

// The default schema decides an unqualified name; a table of that name in another schema that is in the migration makes the answer unknown, never supported.
func TestReviewAmbiguousName(t *testing.T) {
	r := classifyStatementText("ALTER TABLE wallets ADD COLUMN a int", "other", reviewScope())
	if r.Verdict != verdictUnknown || r.Code != "ambiguous_table_name" {
		t.Fatalf("%+v", r)
	}
	r = classifyStatementText("ALTER TABLE sales.wallets ADD COLUMN a int", "other", reviewScope())
	if r.Verdict != verdictSupported {
		t.Fatalf("a qualified name is not ambiguous: %+v", r)
	}
}

// A statement may use an index an earlier statement of the request creates.
func TestReviewCreatedIndexIsTracked(t *testing.T) {
	sc := reviewScope()
	if r := classifyStatementText("CREATE INDEX fresh ON wallets (balance)", "public", sc); r.Verdict != verdictSupported {
		t.Fatalf("%+v", r)
	}
	if r := classifyStatementText("DROP INDEX fresh", "public", sc); r.Verdict != verdictSupported || r.Code != "drop_index" {
		t.Fatalf("an index the request created: %+v", r)
	}
}

func TestReviewTokenizer(t *testing.T) {
	toks := tokenizeSQL(`SELECT E'a\'b;c', E'x\\', 'y'; SELECT 2`)
	if got := len(splitStatements(toks)); got != 2 {
		t.Fatalf("E'' escapes: %d statements, tokens %+v", got, toks)
	}
	// a dollar tag with digits and a non-ASCII letter
	toks = tokenizeSQL("SELECT $a1$ ; $a1$, $é$ ; $é$; SELECT 2")
	if got := len(splitStatements(toks)); got != 2 {
		t.Fatalf("dollar tags: %d statements", got)
	}
	// linear: 60 KB of dollar quotes and of unterminated openings run fast
	for _, src := range []string{strings.Repeat("$$a$$ ", 10000), strings.Repeat("$", 60000), strings.Repeat("$a$ ", 15000), strings.Repeat("/*", 30000), strings.Repeat("'", 60000)} {
		start := time.Now()
		tokenizeSQL(src)
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("tokenizer took %s on %d bytes", d, len(src))
		}
	}
}

// high 2: two tables may have a key of the same name; a key between proposed tables is judged by the table that has it.
func TestReviewForeignKeyNameIsPerTable(t *testing.T) {
	props := []api.AssessedTableProposal{
		{Schema: "public", Table: "a", Method: "hash", DistributionColumn: "id"},
		{Schema: "public", Table: "b", Method: "hash", DistributionColumn: "id"},
	}
	ct := map[string]string{"id": "integer|0"}
	cat := assessCatalog{Tables: map[tableKey]assessTable{
		{"public", "a"}:     {Exists: true, ColTypes: ct},
		{"public", "b"}:     {Exists: true, ColTypes: ct},
		{"public", "other"}: {Exists: true},
	}, Edges: []relEdge{{Name: "fk", Child: tableKey{"public", "b"}, Parent: tableKey{"public", "a"}, Cols: []string{"id"}, RefCols: []string{"id"}}}}
	// the extension also reports a key of the same name on another table that refers to a: that one is not a key of the set
	reports := map[tableKey]assessReport{
		{"public", "a"}: {Blockers: []api.TableBlocker{{Code: "referenced_by_plain_table", Object: "fk"}, {Code: "referenced_by_plain_table", Object: "fk"}}},
		{"public", "b"}: {Blockers: []api.TableBlocker{{Code: "foreign_key_plain_table", Object: "fk"}}},
	}
	out := buildAssessment("d", "public", props, cat, reports, nil, nil)
	var blockers []string
	for _, tb := range out.Tables {
		for _, g := range tb.Groups {
			for _, f := range g.Findings {
				if f.Severity == "blocker" {
					blockers = append(blockers, tb.Table+":"+f.Code)
				}
			}
		}
	}
	// the set accounts for one referenced_by line and the key of b; the second referenced_by line is a key outside the set and stays a blocker
	if len(blockers) != 1 || blockers[0] != "a:referenced_by_plain_table" {
		t.Fatalf("blockers %v", blockers)
	}
	if out.Verdict != "needsChanges" {
		t.Fatalf("verdict %s", out.Verdict)
	}
}

func TestReviewColocationOfAKeyBetweenProposedTables(t *testing.T) {
	mk := func(typeA, typeB string, bcB *int, withB *api.TableRef) api.DistributionAssessment {
		props := []api.AssessedTableProposal{
			{Schema: "public", Table: "a", Method: "hash", DistributionColumn: "id"},
			{Schema: "public", Table: "b", Method: "hash", DistributionColumn: "id", BucketCount: bcB, ColocateWith: withB},
		}
		cat := assessCatalog{Tables: map[tableKey]assessTable{
			{"public", "a"}: {Exists: true, ColTypes: map[string]string{"id": typeA}},
			{"public", "b"}: {Exists: true, ColTypes: map[string]string{"id": typeB}},
		}, Edges: []relEdge{{Name: "fk", Child: tableKey{"public", "b"}, Parent: tableKey{"public", "a"}, Cols: []string{"id"}, RefCols: []string{"id"}}}}
		reports := map[tableKey]assessReport{{"public", "b"}: {Blockers: []api.TableBlocker{{Code: "foreign_key_plain_table", Object: "fk"}}}}
		return buildAssessment("d", "public", props, cat, reports, nil, nil)
	}
	code := func(a api.DistributionAssessment) string {
		for _, tb := range a.Tables {
			for _, g := range tb.Groups {
				for _, f := range g.Findings {
					if f.Object == "fk" {
						return f.Severity + ":" + f.Code
					}
				}
			}
		}
		return ""
	}
	n := 16
	if got := code(mk("integer|0", "integer|0", nil, nil)); got != "note:foreign_key_set" {
		t.Fatalf("same type: %s", got)
	}
	if got := code(mk("integer|0", "bigint|0", nil, nil)); got != "blocker:foreign_key_other_group" {
		t.Fatalf("other type: %s", got)
	}
	if got := code(mk("integer|0", "integer|100", nil, nil)); got != "blocker:foreign_key_other_group" {
		t.Fatalf("other collation: %s", got)
	}
	if got := code(mk("integer|0", "integer|0", &n, nil)); got != "blocker:foreign_key_other_group" {
		t.Fatalf("other bucket count: %s", got)
	}
	if got := code(mk("integer|0", "integer|0", &n, &api.TableRef{Schema: "public", Table: "a"})); got != "note:foreign_key_set" {
		t.Fatalf("colocateWith the parent: %s", got)
	}
	if got := code(mk("", "", nil, nil)); got != "warning:foreign_key_colocation_unknown" {
		t.Fatalf("unknown types: %s", got)
	}
	if v := mk("", "", nil, nil).Verdict; v != "needsReview" {
		t.Fatalf("an undecided colocation must not read ready: %s", v)
	}
}

func TestReviewVerdictNeedsReview(t *testing.T) {
	props := []api.AssessedTableProposal{{Schema: "public", Table: "orders", Method: "hash", DistributionColumn: "id"}}
	cat := assessCatalog{Tables: map[tableKey]assessTable{{"public", "orders"}: {Exists: true}}}
	stmts := []api.AssessedStatementInput{{SQL: "DO $$ BEGIN NULL; END $$"}}
	a := buildAssessment("d", "public", props, cat, map[tableKey]assessReport{{"public", "orders"}: {}}, stmts, []stmtResult{unknown("dynamic_sql", "x")})
	if a.Verdict != "needsReview" || a.Summary.StatementsToRehearse != 1 {
		t.Fatalf("%s %+v", a.Verdict, a.Summary)
	}
	a = buildAssessment("d", "public", props, cat, map[tableKey]assessReport{{"public", "orders"}: {}}, nil, nil)
	if a.Verdict != "ready" || a.DefaultSchema != "public" {
		t.Fatalf("%s %s", a.Verdict, a.DefaultSchema)
	}
	a = buildAssessment("d", "public", props, cat, map[tableKey]assessReport{{"public", "orders"}: {}}, stmts, []stmtResult{refused("x", "y", "")})
	if a.Verdict != "needsChanges" {
		t.Fatal(a.Verdict)
	}
}

// The size of a table that was never analyzed is not known: a reference table is then not offered as a way that keeps every guarantee; a table with
// a key to a hash table cannot be a reference table at all.
func TestReviewReferenceTableAlternative(t *testing.T) {
	p := api.AssessedTableProposal{Schema: "public", Table: "t", Method: "hash", DistributionColumn: "a"}
	fs := []api.Finding{{Severity: "blocker", Code: "unique_without_distribution_column", Object: "u1"}}
	tb := assessTable{Exists: true, Uniques: []assessUnique{{Name: "u1", Columns: []string{"x"}}}}
	var ref *api.Alternative
	alts := alternativesFor(p, tb, fs, false)
	for i := range alts {
		if alts[i].Kind == "referenceTable" {
			ref = &alts[i]
		}
	}
	if ref == nil || ref.PreservesGuarantees || !ref.NeedsReview || !strings.Contains(ref.Description, "ANALYZE") {
		t.Fatalf("unknown size: %+v", ref)
	}
	tb.Rows = i64(10)
	for _, a := range alternativesFor(p, tb, fs, true) {
		if a.Kind == "referenceTable" {
			t.Fatal("a table with a key to a hash table cannot be a reference table")
		}
	}
	for _, a := range alternativesFor(p, tb, fs, false) {
		if a.Kind == "referenceTable" && (!a.PreservesGuarantees || !strings.Contains(a.Description, "immutable")) {
			t.Fatalf("%+v", a)
		}
		if a.Kind == "extendUniqueKey" && !strings.Contains(a.Description, "foreign keys of other tables") {
			t.Fatalf("%+v", a)
		}
	}
}

func TestReviewLimits(t *testing.T) {
	var many []api.AssessedTableProposal
	for i := 0; i < assessMaxTables+1; i++ {
		many = append(many, api.AssessedTableProposal{Schema: "public", Table: "t" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + string(rune('a'+i/26)), Method: "reference"})
	}
	if _, _, err := validateAssessment("d", api.DistributionAssessmentRequest{Tables: many}); err == nil {
		t.Fatal("more tables than the limit")
	}
	big := strings.Repeat("a", assessMaxStatement-1)
	var st []api.AssessedStatementInput
	for i := 0; i < 10; i++ {
		st = append(st, api.AssessedStatementInput{SQL: big})
	}
	_, _, err := validateAssessment("d", api.DistributionAssessmentRequest{Tables: many[:1], Statements: st})
	if err == nil {
		t.Fatalf("more bytes than the limit: %v", err)
	}
	var tail []api.AssessedStatementInput
	for i := 0; i < 450; i++ {
		tail = append(tail, api.AssessedStatementInput{SQL: strings.Repeat("a", 1200)})
	}
	if _, _, err := validateAssessment("d", api.DistributionAssessmentRequest{Tables: many[:1], Statements: tail}); err == nil {
		t.Fatal("540000 bytes in all must be refused")
	}
}

// The check stops when the request is cancelled.
func TestReviewCancelled(t *testing.T) {
	o := &Ops{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := o.AssessDistribution(ctx, "d", api.DistributionAssessmentRequest{Tables: []api.AssessedTableProposal{{Schema: "public", Table: "t", Method: "reference"}}})
	if err == nil {
		t.Fatal("expected an error")
	}
}

// R2-1: an unqualified name may be read by the server in another schema through its search path; a table of that name that is distributed already (and not in
// the request) makes the answer unknown, never notAffected.
func TestReviewAmbiguousWithADistributedTableOfAnotherSchema(t *testing.T) {
	cat := assessCatalog{Tables: map[tableKey]assessTable{
		{"public", "payments"}: {Exists: true},
		{"app", "payments"}:    {Exists: true, Distributed: true, DistColumn: "id"},
	}, DistSchemas: []string{"app"}}
	sc := newPlannedScope(cat, nil)
	r := classifyStatementText("ALTER TABLE payments ENABLE ROW LEVEL SECURITY", "public", sc)
	if r.Verdict != verdictUnknown || r.Code != "ambiguous_table_name" {
		t.Fatalf("%+v", r)
	}
	if r := classifyStatementText("ALTER TABLE public.payments ENABLE ROW LEVEL SECURITY", "public", sc); r.Verdict != verdictNotAffected {
		t.Fatalf("a qualified name is not ambiguous: %+v", r)
	}
	// the first pass asks the catalog about the bare name
	col := &collectScope{names: map[tableKey]bool{}}
	classifyStatementText("ALTER TABLE payments ADD COLUMN a int", "public", col)
	if !col.names[tableKey{"", "payments"}] {
		t.Fatalf("bare name not recorded: %v", col.names)
	}
}

// R2-2: the constant defaults the extension accepts are never refused.
func TestReviewConstantDefaults(t *testing.T) {
	for _, d := range []string{"NULL", ".5", "0x1F", "(1)::int", "CAST(1 AS int)", "-1", "(1)", "'a'::text", "true"} {
		r := classifyStatementText("ALTER TABLE wallets ADD COLUMN c int DEFAULT "+d, "public", reviewScope())
		if r.Verdict == verdictRefused {
			t.Errorf("DEFAULT %s: %+v", d, r)
		}
	}
	for _, d := range []string{"NULL", "(1)::int", "CAST(1 AS int)"} {
		if r := classifyStatementText("ALTER TABLE wallets ADD COLUMN c int DEFAULT "+d, "public", reviewScope()); r.Verdict != verdictSupported {
			t.Errorf("DEFAULT %s should be supported: %+v", d, r)
		}
	}
	for _, d := range []string{"now()", "CURRENT_TIMESTAMP", "random()", "nextval('s')"} {
		if r := classifyStatementText("ALTER TABLE wallets ADD COLUMN c int DEFAULT "+d, "public", reviewScope()); r.Verdict != verdictRefused {
			t.Errorf("DEFAULT %s should be refused: %+v", d, r)
		}
	}
}
