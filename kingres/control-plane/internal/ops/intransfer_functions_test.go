// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"testing"
)

// A CHECK, a default or a view of the source that calls a function of the import's deny list is found by the preflight (review C1).
func TestFunctionsOfTheSourceAreFoundAndTheDeniedOnesRefused(t *testing.T) {
	sql := "CREATE TABLE public.t (id integer PRIMARY KEY, v text DEFAULT pg_catalog.pg_read_file('x'), CONSTRAINT c CHECK ((pg_catalog.set_config('role'::text, 'none'::text, true) <> ''::text)));\n" +
		"CREATE INDEX i ON public.t USING btree (lower(v));\n"
	fns, err := FunctionsOf(sql)
	if err != nil {
		t.Fatal(err)
	}
	denied := map[string]bool{}
	for _, f := range fns {
		if DeniedExpressionFunction(f) {
			denied[f] = true
		}
	}
	if !denied["pg_catalog.set_config"] || !denied["pg_catalog.pg_read_file"] || len(denied) != 2 {
		t.Errorf("functions %v, denied %v", fns, denied)
	}
	for _, ok := range []string{"lower", "pg_catalog.now", "public.digest"} {
		if DeniedExpressionFunction(ok) {
			t.Errorf("%s is allowed", ok)
		}
	}
}

func TestOnlyAnImportOrATransferNameIsAcceptedByTheImportCalls(t *testing.T) {
	for n, want := range map[string]bool{"kingres_import_5_ab": true, "kingres_transfer_5_ab": true, "kingres_clone_5_ab": false, "kingres_snap_5_ab": false, "app": false} {
		if importOrTransferName(n) != want {
			t.Errorf("%s: %v", n, !want)
		}
	}
}

func TestAnEmptyListOfStatementsRunsNothing(t *testing.T) {
	var o *Ops
	n, err := o.IncomingRunStatements(context.Background(), nil, "db", "indexes", ";\n", nil, true)
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}
