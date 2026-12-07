// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The queries of MayReadSource against a real instance: the SELECT privilege on a live table, the ownership of a live database, a table or a database that is gone.
func TestMayReadSourceOnARealInstance(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	for _, q := range []string{`CREATE ROLE reader NOLOGIN`, `CREATE TABLE public.orders (id int)`, `CREATE DATABASE theirs`, `CREATE DATABASE mine OWNER reader`, `SET ROLE reader`} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	table := restoreplan.Request{Kind: restoreplan.KindTable, Database: "postgres", Table: "public.orders", NewName: "public.orders_old"}
	if err := MayReadSource(ctx, c, table); !isForbidden(err) {
		t.Fatalf("a table the role cannot read: %v", err)
	}
	if _, err := in.Connect(t, "postgres").Exec(ctx, `GRANT SELECT ON public.orders TO reader`); err != nil {
		t.Fatal(err)
	}
	if err := MayReadSource(ctx, c, table); err != nil {
		t.Fatalf("a table the role can read: %v", err)
	}
	table.Table = "public.gone"
	if err := MayReadSource(ctx, c, table); !isForbidden(err) {
		t.Fatalf("a table that is gone: %v", err)
	}
	if err := MayReadSource(ctx, c, restoreplan.Request{Kind: restoreplan.KindDatabase, Database: "mine", NewName: "mine2"}); err != nil {
		t.Fatalf("a database the role owns: %v", err)
	}
	for _, d := range []string{"theirs", "nodb"} {
		if err := MayReadSource(ctx, c, restoreplan.Request{Kind: restoreplan.KindDatabase, Database: d, NewName: d + "2"}); !isForbidden(err) {
			t.Fatalf("the database %s: %v", d, err)
		}
	}
}
