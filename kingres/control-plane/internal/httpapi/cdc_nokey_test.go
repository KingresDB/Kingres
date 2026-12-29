// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

type noKeyCdc struct {
	fakeCdc
	noKey []string
}

func (f *noKeyCdc) TablesWithoutKey(context.Context, int64, []string) []string { return f.noKey }

// A mirror is not recorded with a table that the preflight would refuse for having no key, also when the request declares it insert-only.
func TestCreateRefusesATableWithoutAKey(t *testing.T) {
	tables := []api.CdcMirrorTableSpec{{SourceSchema: "src", SourceTable: "g"}, {SourceSchema: "src", SourceTable: "nk", InsertOnly: true}}
	s := &Server{deps: Deps{Cdc: &noKeyCdc{noKey: []string{"src.nk"}}}}
	err := s.checkTableKeys(context.Background(), 1, tables)
	var p *problem.Problem
	if !errors.As(err, &p) || len(p.Errors) != 1 || p.Errors[0].Field != "/tables/1" || p.Errors[0].Code != "tables_without_key" {
		t.Fatalf("%+v", err)
	}
	s = &Server{deps: Deps{Cdc: &noKeyCdc{}}}
	if err := s.checkTableKeys(context.Background(), 1, tables); err != nil {
		t.Fatal(err)
	}
}
