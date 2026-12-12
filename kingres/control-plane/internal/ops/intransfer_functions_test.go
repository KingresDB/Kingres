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

func TestIncomingSeqItemSetsADescendingAndACyclingSequenceFromItsOwnEnd(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	cases := []struct {
		name    string
		s       IncomingSeq
		extreme *int64
		mode    string
		value   int64
		ok      bool
	}{
		{"ascending takes the larger", IncomingSeq{Source: 10}, n(25), "", 25, true},
		{"ascending keeps the source", IncomingSeq{Source: 40}, n(25), "", 40, true},
		{"ascending, never used, empty column", IncomingSeq{NeverCalled: true}, nil, "", 0, false},
		{"ascending, never used, rows with explicit values", IncomingSeq{NeverCalled: true}, n(7), "", 7, true},
		{"descending takes the smaller", IncomingSeq{Source: -10, Descending: true}, n(-25), seqModeDescending, -25, true},
		{"descending keeps the source", IncomingSeq{Source: -40, Descending: true}, n(-25), seqModeDescending, -40, true},
		{"descending below zero is set", IncomingSeq{Source: -3, Descending: true}, nil, seqModeDescending, -3, true},
		{"descending, never used", IncomingSeq{NeverCalled: true, Descending: true}, nil, "", 0, false},
		{"cycling is exact, whatever the column holds", IncomingSeq{Source: 3, Cycle: true}, n(1000), seqModeExact, 3, true},
		{"cycling, never used", IncomingSeq{NeverCalled: true, Cycle: true}, nil, "", 0, false},
	}
	for _, c := range cases {
		it, ok := incomingSeqItem(c.s, c.extreme)
		if ok != c.ok || (ok && (it.Mode != c.mode || it.Value != c.value)) {
			t.Errorf("%s: got mode %q value %d ok %v, wanted %q %d %v", c.name, it.Mode, it.Value, ok, c.mode, c.value, c.ok)
		}
	}
}
