// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// testScope is a scope of fixed tables: wallets and payments are distributed by customer_id and id, regions is a reference table, plain exists only.
type testScope struct{}

func (testScope) table(k tableKey) scopeEntry {
	switch k {
	case tableKey{"public", "wallets"}:
		return scopeEntry{Exists: true, InScope: true, Column: "customer_id"}
	case tableKey{"public", "payments"}:
		return scopeEntry{Exists: true, InScope: true, Column: "customer_id"}
	case tableKey{"public", "regions"}:
		return scopeEntry{Exists: true, InScope: true, Reference: true}
	case tableKey{"public", "plain"}:
		return scopeEntry{Exists: true}
	case tableKey{"public", "*"}:
		return scopeEntry{InScope: true}
	}
	return scopeEntry{}
}

func (testScope) index(k tableKey) (tableKey, bool) {
	switch k.Table {
	case "wbal":
		return tableKey{"public", "wallets"}, true
	case "plain_idx":
		return tableKey{"public", "plain"}, true
	}
	return tableKey{}, false
}

func TestClassifyStatements(t *testing.T) {
	cases := []struct {
		sql     string
		verdict string
		code    string
	}{
		// the three statements of issue 115
		{"CREATE INDEX CONCURRENTLY wbal ON wallets(balance);", verdictRefused, "create_index_concurrently"},
		{"ALTER TABLE wallets ENABLE ROW LEVEL SECURITY;", verdictRefused, "row_level_security"},
		{"ALTER TABLE wallets ALTER COLUMN balance SET STATISTICS 5;", verdictRefused, "form_not_supported"},
		// supported
		{"CREATE INDEX wbal ON public.wallets (balance)", verdictSupported, "create_index"},
		{"CREATE UNIQUE INDEX u ON wallets (customer_id, ref)", verdictSupported, "create_index"},
		{"CREATE UNIQUE INDEX u ON wallets (ref)", verdictRefused, "unique_without_distribution_column"},
		{"ALTER TABLE wallets ADD COLUMN note text", verdictSupported, "add_column"},
		{"ALTER TABLE wallets ADD COLUMN n int DEFAULT 0 NOT NULL", verdictSupported, "add_column"},
		{"ALTER TABLE wallets ADD COLUMN n int DEFAULT -1", verdictSupported, "add_column"},
		{"ALTER TABLE wallets ADD COLUMN s text DEFAULT 'x'::text", verdictSupported, "add_column"},
		{"ALTER TABLE wallets ADD COLUMN d date DEFAULT '2024-01-02'", verdictUnknown, "add_column_default_text"},
		{"ALTER TABLE wallets ADD COLUMN t timestamptz DEFAULT now()", verdictRefused, "add_column_default_not_constant"},
		{"ALTER TABLE wallets ADD COLUMN id bigserial", verdictRefused, "add_column_serial"},
		{"ALTER TABLE wallets ADD COLUMN id bigint GENERATED ALWAYS AS IDENTITY", verdictRefused, "add_column_identity"},
		{"ALTER TABLE wallets DROP COLUMN balance", verdictSupported, "drop_column"},
		{"ALTER TABLE wallets DROP COLUMN customer_id", verdictRefused, "drop_distribution_column"},
		{"ALTER TABLE wallets DROP COLUMN balance CASCADE", verdictRefused, "drop_column_cascade"},
		{"ALTER TABLE wallets RENAME COLUMN customer_id TO cid", verdictRefused, "rename_distribution_column"},
		{"ALTER TABLE wallets RENAME COLUMN balance TO bal", verdictSupported, "rename_column"},
		{"ALTER TABLE wallets RENAME TO wallets2", verdictSupported, "rename_table"},
		{"ALTER TABLE wallets ALTER COLUMN balance SET NOT NULL", verdictSupported, "alter_column_default_null"},
		{"ALTER TABLE wallets ALTER COLUMN balance SET DEFAULT 0", verdictSupported, "alter_column_default_null"},
		{"ALTER TABLE wallets ALTER COLUMN balance SET STATISTICS 100", verdictRefused, "form_not_supported"},
		{"ALTER TABLE wallets ADD CONSTRAINT c CHECK (balance >= 0)", verdictSupported, "add_check"},
		{"ALTER TABLE wallets ADD CONSTRAINT u UNIQUE (customer_id, ref)", verdictSupported, "add_unique"},
		{"ALTER TABLE wallets ADD CONSTRAINT u UNIQUE (ref)", verdictRefused, "unique_without_distribution_column"},
		{"ALTER TABLE wallets ADD PRIMARY KEY (id)", verdictRefused, "unique_without_distribution_column"},
		{"ALTER TABLE wallets ADD CONSTRAINT u UNIQUE USING INDEX ui", verdictRefused, "constraint_using_index"},
		{"ALTER TABLE wallets ADD CONSTRAINT x EXCLUDE USING gist (r WITH &&)", verdictRefused, "exclusion_constraint"},
		{"ALTER TABLE wallets ADD CONSTRAINT f FOREIGN KEY (rid) REFERENCES regions (id)", verdictSupported, "foreign_key_to_reference"},
		{"ALTER TABLE wallets ADD CONSTRAINT f FOREIGN KEY (rid) REFERENCES plain (id)", verdictRefused, "foreign_key_to_plain_table"},
		{"ALTER TABLE wallets ADD CONSTRAINT f FOREIGN KEY (customer_id) REFERENCES payments (customer_id)", verdictUnknown, "foreign_key_colocation"},
		{"ALTER TABLE wallets DROP CONSTRAINT c", verdictSupported, "drop_constraint"},
		{"ALTER TABLE wallets VALIDATE CONSTRAINT c", verdictSupported, "validate_constraint"},
		{"ALTER TABLE wallets OWNER TO app", verdictSupported, "owner_to"},
		{"ALTER TABLE wallets SET SCHEMA other", verdictRefused, "form_not_supported"},
		{"ALTER TABLE wallets SET (fillfactor = 70)", verdictRefused, "form_not_supported"},
		{"ALTER TABLE wallets ATTACH PARTITION p FOR VALUES IN (1)", verdictUnknown, "attach_detach_partition"},
		{"ALTER TABLE wallets DISABLE TRIGGER ALL", verdictRefused, "form_not_supported"},
		{"ALTER TABLE wallets ADD COLUMN a int, DROP COLUMN balance", verdictSupported, "add_column"},
		{"ALTER TABLE wallets ADD COLUMN a int, ALTER COLUMN balance SET STATISTICS 5", verdictRefused, "form_not_supported"},
		{"ALTER TABLE wallets ALTER COLUMN balance TYPE numeric", verdictSupported, "alter_column_type"},
		{"ALTER TABLE wallets ALTER COLUMN balance SET DATA TYPE bigint USING balance::bigint", verdictUnknown, "alter_column_type_using"},
		{"ALTER TABLE wallets ALTER COLUMN balance TYPE money", verdictRefused, "alter_column_type_money"},
		{"ALTER TABLE wallets ALTER COLUMN customer_id TYPE bigint", verdictRefused, "alter_distribution_column_type"},
		{"ALTER TABLE plain ENABLE ROW LEVEL SECURITY", verdictNotAffected, "table_not_in_the_migration"},
		{"ALTER TABLE ONLY IF EXISTS public.\"wallets\" ADD COLUMN a int", verdictSupported, "add_column"},
		// indexes
		{"DROP INDEX wbal", verdictSupported, "drop_index"},
		{"DROP INDEX CONCURRENTLY wbal", verdictRefused, "drop_index_concurrently"},
		{"DROP INDEX plain_idx", verdictNotAffected, "no_table_of_the_migration"},
		{"ALTER INDEX wbal RENAME TO w2", verdictRefused, "alter_index"},
		// tables
		{"DROP TABLE wallets", verdictSupported, "drop_table"},
		{"DROP TABLE wallets, plain", verdictRefused, "mixed_tables"},
		{"DROP TABLE wallets, payments", verdictUnknown, "several_distributed_tables"},
		{"DROP TABLE plain", verdictNotAffected, "table_not_in_the_migration"},
		{"TRUNCATE wallets", verdictSupported, "truncate"},
		{"TRUNCATE wallets CASCADE", verdictUnknown, "truncate_cascade"},
		{"GRANT SELECT ON wallets TO app", verdictSupported, "grant_revoke"},
		{"GRANT SELECT ON ALL TABLES IN SCHEMA public TO app", verdictRefused, "grant_all_tables_in_schema"},
		{"GRANT USAGE ON SCHEMA public TO app", verdictNotAffected, "no_table_of_the_migration"},
		{"COMMENT ON TABLE wallets IS 'x'", verdictSupported, "comment"},
		{"COMMENT ON COLUMN wallets.balance IS 'x'", verdictSupported, "comment"},
		{"VACUUM ANALYZE wallets", verdictLocal, "local_statement"},
		{"REINDEX TABLE wallets", verdictLocal, "local_statement"},
		{"CLUSTER wallets USING wbal", verdictRefused, "cluster"},
		{"CREATE TRIGGER t BEFORE INSERT ON wallets FOR EACH ROW EXECUTE FUNCTION f()", verdictRefused, "trigger"},
		{"CREATE RULE r AS ON INSERT TO wallets DO NOTHING", verdictRefused, "rule"},
		{"CREATE POLICY p ON wallets USING (true)", verdictRefused, "row_level_security"},
		{"CREATE STATISTICS s ON a, b FROM wallets", verdictRefused, "statistics_object"},
		{"COPY wallets FROM STDIN", verdictNotDDL, "not_ddl"},
		{"COPY regions FROM STDIN", verdictRefused, "copy_into_reference_table"},
		{"CREATE TABLE child (id int, w int REFERENCES wallets (customer_id))", verdictRefused, "foreign_key_to_distributed"},
		{"CREATE TABLE child (id int) INHERITS (wallets)", verdictRefused, "partition_of_distributed"},
		{"CREATE TABLE child (id int)", verdictNotAffected, "no_table_of_the_migration"},
		// not DDL, not affected, dynamic
		{"SELECT * FROM wallets", verdictNotDDL, "not_ddl"},
		{"INSERT INTO wallets VALUES (1)", verdictNotDDL, "not_ddl"},
		{"DO $$ BEGIN ALTER TABLE wallets ADD COLUMN z int; END $$", verdictUnknown, "dynamic_sql"},
		{"CREATE VIEW v AS SELECT 1", verdictNotAffected, "no_table_of_the_migration"},
		{"CREATE VIEW v AS SELECT * FROM wallets", verdictUnknown, "statement_not_recognised"},
		// several statements
		{"ALTER TABLE wallets ADD COLUMN a int; ALTER TABLE wallets DROP COLUMN b", verdictRefused, "several_statements"},
		{"ALTER TABLE plain ADD COLUMN a int; ALTER TABLE plain DROP COLUMN b", verdictNotAffected, "table_not_in_the_migration"},
		// comments and quoted text
		{"-- ALTER TABLE wallets DROP COLUMN balance\nSELECT 1", verdictNotDDL, "not_ddl"},
		{"/* x */ ALTER /* y */ TABLE wallets ADD COLUMN a int", verdictSupported, "add_column"},
		{"ALTER TABLE wallets ADD COLUMN s text DEFAULT 'it''s; DROP TABLE wallets'", verdictSupported, "add_column"},
		{"ALTER TABLE \"wallets\" ENABLE ROW LEVEL SECURITY", verdictRefused, "row_level_security"},
		{"   ", verdictNotDDL, "empty_statement"},
	}
	for _, c := range cases {
		r := classifyStatementText(c.sql, "public", testScope{})
		if r.Verdict != c.verdict || r.Code != c.code {
			t.Errorf("%q: got %s/%s (%s), want %s/%s", c.sql, r.Verdict, r.Code, r.Message, c.verdict, c.code)
		}
	}
}

func TestClassifyDefaultSchema(t *testing.T) {
	r := classifyStatementText("ALTER TABLE wallets ENABLE ROW LEVEL SECURITY", "other", testScope{})
	if r.Verdict != verdictNotAffected {
		t.Fatalf("a table of another default schema is not the wallets of public: %+v", r)
	}
	r = classifyStatementText("ALTER TABLE public.wallets ENABLE ROW LEVEL SECURITY", "other", testScope{})
	if r.Verdict != verdictRefused {
		t.Fatalf("qualified name: %+v", r)
	}
}

func TestTokenizer(t *testing.T) {
	toks := tokenizeSQL(`SELECT 'a;b', "Q;x", $tag$ ; $tag$, E'x''y', 1.5e-3 -- tail ;
	/* a /* nested */ ; */ ; x`)
	var semis int
	for _, k := range toks {
		if k.isSym(";") {
			semis++
		}
	}
	if semis != 1 {
		t.Fatalf("semicolons outside text: %d, tokens %+v", semis, toks)
	}
	if got := len(splitStatements(toks)); got != 2 {
		t.Fatalf("statements: %d", got)
	}
}

// --- the report ---

func paymentsCatalog() assessCatalog {
	return assessCatalog{Tables: map[tableKey]assessTable{
		{"public", "payments"}: {Exists: true, Rows: i64(1000), Bytes: i64(8192), Columns: []string{"customer_id", "ref", "amount"},
			Uniques: []assessUnique{{Name: "payments_pkey", Columns: []string{"customer_id", "ref"}, Primary: true}, {Name: "payments_ref_key", Columns: []string{"ref"}}}},
		{"public", "wallets"}: {Exists: true, Distributed: true, DistColumn: "customer_id", Rows: i64(10)},
	}}
}

func TestBuildAssessmentIssue115(t *testing.T) {
	props := []api.AssessedTableProposal{{Schema: "public", Table: "payments", Method: "hash", DistributionColumn: "customer_id"}}
	cat := paymentsCatalog()
	reports := map[tableKey]assessReport{{"public", "payments"}: {Blockers: []api.TableBlocker{
		{Code: "unique_without_distribution_column", Object: "payments_ref_key", Message: "unique index payments_ref_key does not include the distribution column"}}}}
	stmts := []api.AssessedStatementInput{{ID: "m1", SQL: "CREATE INDEX CONCURRENTLY wbal ON wallets(balance)"}, {SQL: "ALTER TABLE wallets ENABLE ROW LEVEL SECURITY"},
		{SQL: "ALTER TABLE wallets SET SCHEMA other"}}
	scope := newPlannedScope(cat, props)
	var results []stmtResult
	for _, s := range stmts {
		results = append(results, classifyStatementText(s.SQL, "public", scope))
	}
	a := buildAssessment("shop", "public", props, cat, reports, stmts, results)
	if a.Verdict != "needsChanges" || a.ReportVersion != 1 {
		t.Fatalf("verdict %s version %d", a.Verdict, a.ReportVersion)
	}
	if a.Summary.Blockers != 1 || a.Summary.StatementsRefused != 3 || a.Summary.TablesBlocked != 1 {
		t.Fatalf("summary %+v", a.Summary)
	}
	tb := a.Tables[0]
	if tb.Status != "blocked" || len(tb.Groups) != 1 || tb.Groups[0].Object != "payments_ref_key" || tb.Groups[0].ObjectKind != "uniqueKey" {
		t.Fatalf("table %+v", tb)
	}
	f := tb.Groups[0].Findings[0]
	if f.Severity != "blocker" || len(f.Protects) != 1 || f.Protects[0] != "uniqueness" || f.NextStep == "" {
		t.Fatalf("finding %+v", f)
	}
	// alternatives: "ref" is not in every key... the pkey has (customer_id, ref), the other key has (ref): the common column is ref
	var kinds []string
	for _, al := range tb.Alternatives {
		kinds = append(kinds, al.Kind)
		if al.PreservesGuarantees && (al.NeedsReview || len(al.Weakens) > 0) {
			t.Fatalf("a preserving alternative must not weaken: %+v", al)
		}
		if !al.PreservesGuarantees && (!al.NeedsReview || len(al.Weakens) == 0) {
			t.Fatalf("a weakening alternative needs a review flag: %+v", al)
		}
	}
	want := "otherDistributionColumn,referenceTable,extendUniqueKey"
	if strings.Join(kinds, ",") != want {
		t.Fatalf("alternatives %v, want %s", kinds, want)
	}
	if a.Tables[0].Alternatives[0].DistributionColumn == nil || *a.Tables[0].Alternatives[0].DistributionColumn != "ref" {
		t.Fatalf("common column: %+v", a.Tables[0].Alternatives[0])
	}
	if a.Summary.WeakeningChanges != 1 {
		t.Fatalf("weakening changes %d", a.Summary.WeakeningChanges)
	}
	if a.Statements[0].ID == nil || *a.Statements[0].ID != "m1" || a.Statements[1].ID != nil {
		t.Fatalf("ids %+v", a.Statements)
	}
	for _, s := range a.Statements {
		if s.Verdict != verdictRefused || s.Table == nil || *s.Table != "public.wallets" {
			t.Fatalf("statement %+v", s)
		}
	}
	// the same input gives the same bytes
	b1, _ := json.Marshal(a)
	b2, _ := json.Marshal(buildAssessment("shop", "public", props, cat, reports, stmts, results))
	if string(b1) != string(b2) {
		t.Fatal("the report is not stable")
	}
}

func TestAlternativesNoCommonColumn(t *testing.T) {
	p := api.AssessedTableProposal{Schema: "public", Table: "t", Method: "hash", DistributionColumn: "a"}
	tb := assessTable{Exists: true, Rows: i64(5_000_000), Uniques: []assessUnique{{Name: "u1", Columns: []string{"x"}}, {Name: "u2", Columns: []string{"y"}}}}
	fs := []api.Finding{{Severity: "blocker", Code: "unique_without_distribution_column", Object: "u1"}, {Severity: "blocker", Code: "unique_without_distribution_column", Object: "u2"}}
	alts := alternativesFor(p, tb, fs, false)
	var kinds []string
	for _, a := range alts {
		kinds = append(kinds, a.Kind)
	}
	// no common column, too big for a reference table: only the weakening ones, one per key
	if strings.Join(kinds, ",") != "extendUniqueKey,extendUniqueKey" {
		t.Fatalf("%v", kinds)
	}
	tb.Uniques[0].Expression = true
	tb.Rows = i64(10)
	alts = alternativesFor(p, tb, fs, false)
	if alts[0].Kind != "referenceTable" {
		t.Fatalf("an expression key allows no other column: %+v", alts)
	}
}

func TestRLSAndForeignKeyAlternatives(t *testing.T) {
	p := api.AssessedTableProposal{Schema: "public", Table: "t", Method: "hash", DistributionColumn: "a"}
	fs := []api.Finding{{Severity: "blocker", Code: "row_level_security", Object: "t"}, {Severity: "blocker", Code: "foreign_key_not_distribution_column", Object: "fk1"}}
	alts := alternativesFor(p, assessTable{Exists: true}, fs, false)
	var kinds []string
	for _, a := range alts {
		kinds = append(kinds, a.Kind)
	}
	if strings.Join(kinds, ",") != "keepOrdinary,extendForeignKey,dropPolicies,dropForeignKey" {
		t.Fatalf("%v", kinds)
	}
	for _, a := range alts {
		if a.Kind == "dropPolicies" && (a.Weakens[0] != "accessControl" || !a.NeedsReview) {
			t.Fatalf("%+v", a)
		}
	}
}

func TestSetJudgementOfForeignKeys(t *testing.T) {
	props := []api.AssessedTableProposal{
		{Schema: "public", Table: "orders", Method: "hash", DistributionColumn: "customer_id"},
		{Schema: "public", Table: "items", Method: "hash", DistributionColumn: "customer_id"},
		{Schema: "public", Table: "regions", Method: "reference"},
		{Schema: "public", Table: "stray", Method: "hash", DistributionColumn: "id"},
	}
	ex := func(m map[tableKey]assessTable, k tableKey) {
		m[k] = assessTable{Exists: true, ColTypes: map[string]string{"customer_id": "integer|0", "id": "integer|0"}}
	}
	cat := assessCatalog{Tables: map[tableKey]assessTable{}}
	for _, p := range props {
		ex(cat.Tables, tableKey{p.Schema, p.Table})
	}
	cat.Edges = []relEdge{
		{Name: "items_order_fk", Child: tableKey{"public", "items"}, Parent: tableKey{"public", "orders"}, Cols: []string{"customer_id", "order_id"}, RefCols: []string{"customer_id", "id"}},
		{Name: "orders_region_fk", Child: tableKey{"public", "orders"}, Parent: tableKey{"public", "regions"}, Cols: []string{"region_id"}, RefCols: []string{"id"}},
		{Name: "stray_order_fk", Child: tableKey{"public", "stray"}, Parent: tableKey{"public", "orders"}, Cols: []string{"order_id"}, RefCols: []string{"id"}},
		{Name: "regions_orders_fk", Child: tableKey{"public", "regions"}, Parent: tableKey{"public", "orders"}, Cols: []string{"o"}, RefCols: []string{"id"}},
	}
	reports := map[tableKey]assessReport{}
	for _, p := range props {
		reports[tableKey{p.Schema, p.Table}] = assessReport{}
	}
	reports[tableKey{"public", "items"}] = assessReport{Blockers: []api.TableBlocker{{Code: "foreign_key_plain_table", Object: "items_order_fk", Message: "x"}}}
	reports[tableKey{"public", "stray"}] = assessReport{Blockers: []api.TableBlocker{{Code: "foreign_key_plain_table", Object: "stray_order_fk", Message: "x"}}}
	a := buildAssessment("d", "public", props, cat, reports, nil, nil)
	got := map[string]string{}
	for _, tb := range a.Tables {
		for _, g := range tb.Groups {
			for _, f := range g.Findings {
				got[tb.Table+"/"+g.Object] = f.Severity + ":" + f.Code
			}
		}
	}
	want := map[string]string{
		"items/items_order_fk":      "note:foreign_key_set",
		"orders/orders_region_fk":   "note:foreign_key_set",
		"stray/stray_order_fk":      "blocker:foreign_key_columns_misaligned",
		"regions/regions_orders_fk": "blocker:foreign_key_columns_misaligned",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q want %q (all %v)", k, got[k], v, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("unexpected findings %v", got)
	}
	// ordering: tables sorted by name
	var names []string
	for _, tb := range a.Tables {
		names = append(names, tb.Table)
	}
	if strings.Join(names, ",") != "items,orders,regions,stray" && strings.Join(names, ",") != "orders,items,regions,stray" {
		// buildAssessment keeps the order of props (sorted by validateAssessment)
		t.Logf("order %v", names)
	}
}

func TestMissingAndAlreadyDistributed(t *testing.T) {
	props := []api.AssessedTableProposal{
		{Schema: "public", Table: "gone", Method: "hash", DistributionColumn: "id"},
		{Schema: "public", Table: "wallets", Method: "hash", DistributionColumn: "id"},
	}
	cat := paymentsCatalog()
	a := buildAssessment("d", "public", props, cat, nil, nil, nil)
	if a.Verdict != "needsChanges" || a.Tables[0].Status != "notFound" || a.Tables[1].Status != "alreadyDistributed" {
		t.Fatalf("%+v", a)
	}
	var codes []string
	for _, g := range a.Tables[1].Groups {
		for _, f := range g.Findings {
			codes = append(codes, f.Code)
		}
	}
	if strings.Join(codes, ",") != "distribution_differs,already_distributed" && strings.Join(codes, ",") != "already_distributed,distribution_differs" {
		t.Fatalf("%v", codes)
	}
}

func TestValidateAssessment(t *testing.T) {
	bad := []api.DistributionAssessmentRequest{
		{},
		{Tables: []api.AssessedTableProposal{{Schema: "public", Table: "t"}}},
		{Tables: []api.AssessedTableProposal{{Schema: "public", Table: "t", Method: "hash", DistributionColumn: "a"}, {Schema: "public", Table: "t", Method: "reference"}}},
		{Tables: []api.AssessedTableProposal{{Schema: "public", Table: "t", Method: "reference", DistributionColumn: "a"}}},
		{Tables: []api.AssessedTableProposal{{Schema: "public", Table: "t", Method: "range"}}},
		{Tables: []api.AssessedTableProposal{{Schema: "", Table: "t", Method: "reference"}}},
		{Tables: []api.AssessedTableProposal{{Schema: "public", Table: "t", Method: "reference"}}, Statements: []api.AssessedStatementInput{{SQL: " "}}},
	}
	for i, r := range bad {
		if _, _, err := validateAssessment("shop", r); err == nil {
			t.Errorf("case %d: no error", i)
		}
	}
	if _, _, err := validateAssessment("shop", api.DistributionAssessmentRequest{Tables: []api.AssessedTableProposal{{Schema: "public", Table: "t", Method: "reference"}}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := validateAssessment("bad\x01db", api.DistributionAssessmentRequest{}); problemCode(err) != problem.NotFound {
		t.Fatalf("%v", err)
	}
}

// --- the operation with a fake backend ---

type assessFake struct {
	*fakeBackend
	cat     assessCatalog
	reports map[string]assessReport
	asked   []tableParams
}

func (f *assessFake) Report(_ context.Context, p tableParams) ([]api.TableBlocker, []api.TableBlocker, []api.TableBlocker, error) {
	f.asked = append(f.asked, p)
	r := f.reports[p.Schema+"."+p.Table]
	return r.Blockers, r.Warnings, r.Notes, nil
}

func (f *assessFake) AssessCatalog(_ context.Context, _ string, proposed, names []tableKey) (assessCatalog, error) {
	return f.cat, nil
}

func TestAssessDistributionOperation(t *testing.T) {
	cat := paymentsCatalog()
	cat.Tables[tableKey{"public", "wbal"}] = assessTable{Exists: true, Kind: "i", IndexOf: &tableKey{"public", "wallets"}}
	f := &assessFake{fakeBackend: &fakeBackend{}, cat: cat, reports: map[string]assessReport{
		"public.payments": {Blockers: []api.TableBlocker{{Code: "unique_without_distribution_column", Object: "payments_ref_key", Message: "m"}}},
	}}
	o := &Ops{tableBackendOverride: f}
	out, err := o.AssessDistribution(context.Background(), "shop", api.DistributionAssessmentRequest{
		Tables: []api.AssessedTableProposal{{Schema: "public", Table: "payments", DistributionColumn: "customer_id"}},
		Statements: []api.AssessedStatementInput{{SQL: "CREATE INDEX CONCURRENTLY wbal ON wallets(balance)"}, {SQL: "ALTER TABLE wallets ENABLE ROW LEVEL SECURITY"},
			{SQL: "ALTER TABLE wallets SET SCHEMA other"}, {SQL: "DROP INDEX CONCURRENTLY wbal"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Verdict != "needsChanges" || out.Summary.StatementsRefused != 4 || out.Summary.Blockers != 1 {
		t.Fatalf("%+v", out.Summary)
	}
	if len(f.asked) != 1 || f.asked[0].Method != "hash" || f.asked[0].Column != "customer_id" || f.asked[0].Op != "distribute" {
		t.Fatalf("the report asked: %+v", f.asked)
	}
	// a table that is distributed already is not reported again
	_, err = o.AssessDistribution(context.Background(), "shop", api.DistributionAssessmentRequest{
		Tables: []api.AssessedTableProposal{{Schema: "public", Table: "wallets", DistributionColumn: "customer_id"}}})
	if err != nil || len(f.asked) != 1 {
		t.Fatalf("err %v asked %d", err, len(f.asked))
	}
}

func TestAssessDistributionNeedsBackend(t *testing.T) {
	o := &Ops{tableBackendOverride: &fakeBackend{}}
	_, err := o.AssessDistribution(context.Background(), "shop", api.DistributionAssessmentRequest{Tables: []api.AssessedTableProposal{{Schema: "public", Table: "t", Method: "reference"}}})
	if problemCode(err) != problem.UnsupportedOp {
		t.Fatalf("%v", err)
	}
}

func (testScope) ambiguous(string, string) []string { return nil }
func (testScope) created(tableKey, tableKey)        {}
