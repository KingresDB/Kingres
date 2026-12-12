// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

func TestRouterAcceptsFK(t *testing.T) {
	sh := func(types ...string) cdcnative.TableShape {
		s := cdcnative.TableShape{Key: []string{"id"}}
		for i, ty := range types {
			s.Columns = append(s.Columns, cdcnative.ShapeColumn{Name: []string{"id", "cust"}[i], Type: ty})
		}
		return s
	}
	rec := func(kind string) cdcstore.TableRecord { return cdcstore.TableRecord{Kind: kind} }
	fk := cdccutover.SourceFK{Columns: []string{"cust"}, RefColumns: []string{"id"}}
	dist := func(col string) cdcstore.TableRecord {
		return cdcstore.TableRecord{Kind: "distributed", Distribution: []byte(`{"column":"` + col + `"}`)}
	}
	cases := []struct {
		name   string
		t, rt  cdcstore.TableRecord
		ts, rs cdcnative.TableShape
		want   bool
	}{
		{"local to local", rec("local"), rec("local"), sh(), sh(), true},
		{"local to reference", rec("local"), rec("reference"), sh(), sh(), true},
		{"local to distributed", rec("local"), rec("distributed"), sh(), sh(), false},
		{"reference to reference", rec("reference"), rec("reference"), sh(), sh(), true},
		{"reference to distributed", rec("reference"), rec("distributed"), sh(), sh(), false},
		{"reference to local", rec("reference"), rec("local"), sh(), sh(), false},
		{"distributed to reference", rec("distributed"), rec("reference"), sh(), sh(), true},
		{"distributed to local", rec("distributed"), rec("local"), sh(), sh(), false},
		{"distributed to distributed on the distribution columns", dist("cust"), dist("id"), sh("bigint", "bigint"), sh("bigint"), true},
		{"distributed to distributed, another type", dist("cust"), dist("id"), sh("bigint", "integer"), sh("bigint"), false},
		{"distributed to distributed, not the distribution column", dist("id"), dist("id"), sh("bigint", "bigint"), sh("bigint"), false},
		{"a distributed schema", rec("schema"), rec("local"), sh(), sh(), false},
	}
	for _, c := range cases {
		if got := routerAcceptsFK(fk, c.t, c.rt, c.ts, c.rs); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
