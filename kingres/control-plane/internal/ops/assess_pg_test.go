// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The reads of the migration assessment against a real catalog (PostgreSQL 18 or 19). The schema kingres is a stand-in with kingres.dist_table, as in the
// other tests of this package; the report of the extension is supplied by the test (the extension itself is tested by its own suite).

// assessPG reads the catalog for real and answers the report of the extension from a table.
type assessPG struct {
	*fakeBackend
	pg      pgBackend
	reports map[string]assessReport
}

func (b assessPG) Report(_ context.Context, p tableParams) ([]api.TableBlocker, []api.TableBlocker, []api.TableBlocker, error) {
	r := b.reports[p.Schema+"."+p.Table]
	return r.Blockers, r.Warnings, r.Notes, nil
}

func (b assessPG) AssessCatalog(ctx context.Context, db string, proposed, names []tableKey) (assessCatalog, error) {
	return b.pg.AssessCatalog(ctx, db, proposed, names)
}

func TestAssessmentOnARealCatalog(t *testing.T) {
	o, c := relatedStubInstance(t)
	pgExecAll(t, c,
		"ALTER TABLE kingres.dist_table ADD COLUMN method text, ADD COLUMN dist_column name",
		"UPDATE kingres.dist_table SET method = 'reference'",
		"CREATE TABLE payments (customer_id int NOT NULL, ref text UNIQUE NOT NULL, amount bigint, PRIMARY KEY (customer_id, ref))",
		"CREATE TABLE wallets (customer_id int PRIMARY KEY, balance bigint)",
		"CREATE INDEX wbal ON wallets (balance)",
		"CREATE TABLE exprs (a int, b int); CREATE UNIQUE INDEX exprs_lower ON exprs ((a + b))",
		"CREATE TABLE ptab (id int, d date) PARTITION BY RANGE (d); CREATE TABLE ptab_1 PARTITION OF ptab FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')",
		"INSERT INTO kingres.dist_table VALUES ('wallets'::regclass, 'hash', 'customer_id')",
	)
	b := pgBackend{o: o}
	ctx := context.Background()
	cat, err := b.AssessCatalog(ctx, "postgres", []tableKey{{"public", "payments"}, {"public", "orders"}, {"public", "customers"}, {"public", "missing"}, {"public", "exprs"}, {"public", "ptab"}},
		[]tableKey{{"public", "wallets"}, {"public", "wbal"}, {"public", "refs"}, {"public", "ptab_1"}, {"", "wallets"}})
	if err != nil {
		t.Fatal(err)
	}
	pay := cat.Tables[tableKey{"public", "payments"}]
	if !pay.Exists || pay.Distributed || len(pay.Columns) != 3 || pay.Columns[0] != "customer_id" {
		t.Fatalf("payments %+v", pay)
	}
	// the facts of the review: the type and collation of each column, a size that is not known (never analyzed), the partition and its parent, the schemas that hold a distributed table
	if ct := pay.ColTypes["customer_id"]; !strings.HasPrefix(ct, "integer|") {
		t.Fatalf("column types %v", pay.ColTypes)
	}
	if pay.Rows != nil {
		t.Fatalf("a table that was never analyzed has no size estimate, got %d", *pay.Rows)
	}
	if pt := cat.Tables[tableKey{"public", "ptab"}]; !pt.Exists || pt.Kind != "p" || pt.Rows != nil {
		t.Fatalf("partitioned parent %+v", pt)
	}
	if p1 := cat.Tables[tableKey{"public", "ptab_1"}]; p1.ParentOf == nil || *p1.ParentOf != (tableKey{"public", "ptab"}) || p1.ParentDist {
		t.Fatalf("partition %+v", p1)
	}
	if strings.Join(cat.DistSchemas, ",") != "public" {
		t.Fatalf("distributed schemas %v", cat.DistSchemas)
	}
	var us []string
	for _, u := range pay.Uniques {
		us = append(us, u.Name+"="+strings.Join(u.Columns, "+"))
	}
	if strings.Join(us, " ") != "payments_pkey=customer_id+ref payments_ref_key=ref" {
		t.Fatalf("uniques %v", us)
	}
	if !pay.Uniques[0].Primary || pay.Uniques[1].Primary {
		t.Fatalf("primary flags %+v", pay.Uniques)
	}
	if ex := cat.Tables[tableKey{"public", "exprs"}]; len(ex.Uniques) != 1 || !ex.Uniques[0].Expression {
		t.Fatalf("expression index %+v", ex.Uniques)
	}
	if m := cat.Tables[tableKey{"public", "missing"}]; m.Exists {
		t.Fatalf("missing %+v", m)
	}
	if w := cat.Tables[tableKey{"public", "wallets"}]; !w.Distributed || w.Reference || w.DistColumn != "customer_id" {
		t.Fatalf("wallets %+v", w)
	}
	if r := cat.Tables[tableKey{"public", "refs"}]; !r.Distributed || !r.Reference {
		t.Fatalf("refs %+v", r)
	}
	if ix := cat.Tables[tableKey{"public", "wbal"}]; ix.IndexOf == nil || *ix.IndexOf != (tableKey{"public", "wallets"}) {
		t.Fatalf("wbal %+v", ix)
	}
	var edges []string
	for _, e := range cat.Edges {
		edges = append(edges, e.Name+":"+e.Child.Table+"->"+e.Parent.Table+"("+strings.Join(e.Cols, ",")+"|"+strings.Join(e.RefCols, ",")+")")
	}
	if strings.Join(edges, " ") != "orders_customer_fk:orders->customers(tenant_id,customer_id|tenant_id,id)" {
		t.Fatalf("edges %v", edges)
	}

	// the acceptance test of issue 115: the uniqueness blocker and three refused statements in one pass, and nothing changed
	o.tableBackendOverride = assessPG{fakeBackend: &fakeBackend{}, pg: b, reports: map[string]assessReport{
		"public.payments":  {Blockers: []api.TableBlocker{{Code: "unique_without_distribution_column", Object: "payments_ref_key", Message: "the unique index does not include the distribution column"}}},
		"public.orders":    {Blockers: []api.TableBlocker{{Code: "foreign_key_plain_table", Object: "orders_customer_fk", Message: "x"}}},
		"public.customers": {Blockers: []api.TableBlocker{{Code: "referenced_by_plain_table", Object: "orders_customer_fk", Message: "x"}}},
	}}
	before := tableCount(t, c)
	out, err := o.AssessDistribution(ctx, "postgres", api.DistributionAssessmentRequest{
		Tables: []api.AssessedTableProposal{
			{Schema: "public", Table: "payments", DistributionColumn: "customer_id"},
			{Schema: "public", Table: "customers", DistributionColumn: "tenant_id"},
			{Schema: "public", Table: "orders", DistributionColumn: "tenant_id"},
		},
		Statements: []api.AssessedStatementInput{
			{SQL: "CREATE INDEX CONCURRENTLY wbal2 ON wallets(balance)"},
			{SQL: "ALTER TABLE wallets ENABLE ROW LEVEL SECURITY"},
			{SQL: "ALTER TABLE wallets ALTER COLUMN balance TYPE numeric"},
			{SQL: "DROP INDEX wbal"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Verdict != "needsChanges" || out.Summary.Blockers != 1 || out.Summary.StatementsRefused != 3 {
		t.Fatalf("summary %+v", out.Summary)
	}
	for _, tb := range out.Tables {
		switch tb.Table {
		case "payments":
			if tb.Status != "blocked" || len(tb.Alternatives) == 0 {
				t.Errorf("payments %+v", tb)
			}
		case "orders", "customers":
			// the key between the two proposed tables is judged as a set, not as a blocker
			if tb.Status != "ready" {
				t.Errorf("%s %+v", tb.Table, tb)
			}
		}
	}
	if v := out.Statements[3].Verdict; v != verdictSupported {
		t.Errorf("DROP INDEX of an index of a distributed table: %s", v)
	}
	if after := tableCount(t, c); after != before {
		t.Fatalf("the assessment changed the catalog: %d tables before, %d after", before, after)
	}
	var n int
	if err := c.QueryRow(ctx, "SELECT count(*) FROM kingres.dist_table").Scan(&n); err != nil || n != 2 {
		t.Fatalf("dist_table rows %d %v", n, err)
	}
}

func tableCount(t *testing.T, c *pgx.Conn) int {
	t.Helper()
	var n int
	if err := c.QueryRow(context.Background(), "SELECT count(*) FROM pg_catalog.pg_class WHERE relnamespace = 'public'::pg_catalog.regnamespace").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
