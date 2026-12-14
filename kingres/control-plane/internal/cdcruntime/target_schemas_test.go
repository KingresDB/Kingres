// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

type recNodes struct {
	Nodes
	servers []string
	ran     map[string][]string
}

func (r *recNodes) Servers(context.Context, string) ([]string, error) { return r.servers, nil }
func (r *recNodes) Exec(_ context.Context, _ string, srv string, stmts []string) error {
	r.ran[srv] = append(r.ran[srv], stmts...)
	return nil
}

func TestTargetSchemasAreNeverGrantedToPublic(t *testing.T) {
	rn := &recNodes{servers: []string{"a", "b"}, ran: map[string][]string{}}
	d := &Driver{Nodes: rn, ServiceRole: "kingres_service"}
	recs := []cdcstore.TableRecord{{TargetSchema: "src", TargetTable: "t1", State: "streaming"}, {TargetSchema: "src", TargetTable: "t2", State: "streaming"}, {TargetSchema: "public", TargetTable: "p", State: "streaming"}}
	if err := d.ensureTargetSchemas(context.Background(), cdcstore.Mirror{Database: "db"}, recs); err != nil {
		t.Fatal(err)
	}
	for srv, stmts := range rn.ran {
		if len(stmts) != 1 || !strings.HasPrefix(stmts[0], "CREATE SCHEMA IF NOT EXISTS") {
			t.Fatalf("%s: %v", srv, stmts)
		}
		for _, s := range stmts {
			if strings.Contains(strings.ToUpper(s), "PUBLIC") && !strings.Contains(s, "public.") {
				t.Fatalf("a statement names PUBLIC: %s", s)
			}
		}
	}
	// the finish gives the named owner, and nobody else, the right to use the schema
	rn.ran = map[string][]string{}
	if err := d.grantOwnerSchemaUsage(context.Background(), cdcstore.Mirror{Database: "db"}, rn.servers, recs, "alice"); err != nil {
		t.Fatal(err)
	}
	for srv, stmts := range rn.ran {
		if len(stmts) != 1 || !strings.Contains(stmts[0], `GRANT USAGE ON SCHEMA "src" TO "alice"`) || strings.Contains(strings.ToUpper(stmts[0]), "TO PUBLIC") || !strings.Contains(stmts[0], "kingres_service") {
			t.Fatalf("%s: %v", srv, stmts)
		}
	}
	// a role name with a quote or a semicolon stays one identifier
	st, err := ownerSchemaUsage("src", "svc", `a"b; drop`)
	if err != nil || !strings.Contains(st, `"a""b; drop"`) {
		t.Fatalf("%v %s", err, st)
	}
}
