// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

type noKeyCdc struct {
	fakeCdc
	refused []cdcnative.TableRefusal
	asked   map[string]bool
}

func (f *noKeyCdc) KeyRefusals(_ context.Context, _ int64, insertOnly map[string]bool) []cdcnative.TableRefusal {
	f.asked = insertOnly
	return f.refused
}

// A mirror is not recorded with a table that the preflight would refuse for its key, also when the request declares it insert-only.
func TestCreateRefusesATableForItsKey(t *testing.T) {
	tables := []api.CdcMirrorTableSpec{{SourceSchema: "src", SourceTable: "g"}, {SourceSchema: "src", SourceTable: "nk", InsertOnly: true}}
	f := &noKeyCdc{refused: []cdcnative.TableRefusal{{Table: "src.nk", Code: "tables_without_key", Text: "no key"}}}
	s := &Server{deps: Deps{Cdc: f}}
	err := s.checkTableKeys(context.Background(), 1, tables)
	var p *problem.Problem
	if !errors.As(err, &p) || len(p.Errors) != 1 || p.Errors[0].Field != "/tables/1" || p.Errors[0].Code != "tables_without_key" || !f.asked["src.nk"] || f.asked["src.g"] {
		t.Fatalf("%+v %v", err, f.asked)
	}
	s = &Server{deps: Deps{Cdc: &noKeyCdc{}}}
	if err := s.checkTableKeys(context.Background(), 1, tables); err != nil {
		t.Fatal(err)
	}
}
