// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The preflight of an outgoing live transfer accepts the replica identity of a table exactly when PostgreSQL lets the application update the table once it is
// published. A deferrable primary key was accepted, and the publication then made every UPDATE and DELETE of the application fail.
func TestLeavesAreAcceptedExactlyWhenAPublishedTableCanBeUpdated(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	ctx := context.Background()
	c := pgtest.Start(t, nil).Connect(t, "postgres")
	for _, v := range []struct {
		name, ddl string
		ok        bool
	}{
		{"pk", "CREATE TABLE pk (a int PRIMARY KEY, b int)", true},
		{"pk_deferrable", "CREATE TABLE pk_deferrable (a int PRIMARY KEY DEFERRABLE, b int)", false},
		{"pk_deferred", "CREATE TABLE pk_deferred (a int PRIMARY KEY DEFERRABLE INITIALLY DEFERRED, b int)", false},
		{"pk_deferrable_full", "CREATE TABLE pk_deferrable_full (a int PRIMARY KEY DEFERRABLE, b int); ALTER TABLE pk_deferrable_full REPLICA IDENTITY FULL", true},
		{"nokey", "CREATE TABLE nokey (a int, b int)", false},
		{"by_index", "CREATE TABLE by_index (a int NOT NULL, b int); CREATE UNIQUE INDEX by_index_a ON by_index (a); ALTER TABLE by_index REPLICA IDENTITY USING INDEX by_index_a", true},
	} {
		if _, err := c.Exec(ctx, v.ddl+"; INSERT INTO "+v.name+" VALUES (1, 1); CREATE PUBLICATION p_"+v.name+" FOR TABLE "+v.name); err != nil {
			t.Fatal(v.name, err)
		}
		_, uerr := c.Exec(ctx, "UPDATE "+v.name+" SET b = 2")
		if (uerr == nil) != v.ok {
			t.Errorf("%s: PostgreSQL's answer to the update of the published table: %v", v.name, uerr)
		}
		var schema, name, ident, primary, index string
		if err := c.QueryRow(ctx, leavesSQL, "public."+v.name).Scan(&schema, &name, &ident, &primary, &index); err != nil {
			t.Fatal(v.name, err)
		}
		l := livetransfer.LeafFacts{Schema: schema, Name: name, Identity: ident[0], HasPrimary: primary == "true", IndexUsable: index == "true"}
		if got := livetransfer.ReplicaIdentityOK(l); got != (uerr == nil) {
			t.Errorf("%s: the preflight says %v, the update of the published table gave %v", v.name, got, uerr)
		}
	}
}
