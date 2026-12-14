// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
)

func TestTheReportShowsEachSourceColumnAndItsTargetName(t *testing.T) {
	st := &cce.Structure{Table: cce.TableName{Schema: "SRC", Name: "T"}, Columns: []cce.Column{{Name: "ID", SourceType: "NUMBER"}, {Name: "OrderId", SourceType: "NUMBER"}}}
	if columnNames(st) != "" {
		t.Fatal("nothing changes on an unfolded structure")
	}
	f, _ := cce.FoldColumnNames(cce.KindOracle, "lower", st)
	note := columnNames(f)
	if !strings.Contains(note, "ID -> id") || !strings.Contains(note, "OrderId -> OrderId") || !strings.Contains(note, "SRC.T") {
		t.Fatal(note)
	}
	sh, _, _ := shapeOf(cdcmap.Oracle, f)
	if sh.Columns[0].Name != "id" || sh.Columns[1].Name != "OrderId" {
		t.Fatalf("the target shape has the target names: %#v", sh.Columns)
	}
}

func TestTheVerificationAsksTheSourceForItsOwnColumnNames(t *testing.T) {
	c := &dbzCutSource{kind: cdcmap.DB2}
	c.srcName("SRC.T", "id", "ID")
	c.srcName("SRC.T", "OrderId", "OrderId")
	got := c.sourceCols("SRC.T", []string{"id", "OrderId", "other"})
	if got[0] != "ID" || got[1] != "OrderId" || got[2] != "other" {
		t.Fatal(got)
	}
	if fk := c.targetCols([]string{"REF_ID", "Mixed"}); fk[0] != "ref_id" || fk[1] != "Mixed" {
		t.Fatal(fk)
	}
}
