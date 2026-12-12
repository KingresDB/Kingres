// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

func TestInRecordRequestKeepsTheEffectiveChoices(t *testing.T) {
	r := liveInRecord{ID: 3, Database: "landed", ConnectionID: 9, Options: liveInOptions{Acknowledge: []string{"insert_only:public.nk"}, SourcePublication: "mypub",
		Tables: []livetransfer.InTableReport{
			{Schema: "public", Name: "a", Kind: "distributed", Proposal: &livetransfer.InTableChoice{Schema: "public", Name: "a", Kind: "distributed", Distribution: &livetransfer.InDistribution{Column: "id"}}},
			{Schema: "public", Name: "gone", Kind: "local", State: "excluded"},
			{Schema: "public", Name: "b", Kind: "local"},
		}}}
	req := r.request()
	if req.Database != "landed" || req.ConnectionID != 9 || req.SourcePublication != "mypub" || len(req.Acknowledge) != 1 {
		t.Fatalf("%+v", req)
	}
	if len(req.Tables) != 2 || req.Tables[0].Distribution == nil || req.Tables[0].Distribution.Column != "id" || req.Tables[1].Name != "b" {
		t.Errorf("the excluded table must not be in the request: %+v", req.Tables)
	}
}

func TestInCodesNeverCarryText(t *testing.T) {
	if codeOf(&applier.ErrRowMissing{Table: "t"}) != "row_missing" || codeOf(errStructureChanged) != "structure_changed" || codeOf(applier.ErrFenced) != "fenced" {
		t.Error("codes")
	}
	if codeOf(errors.New("password=secret")) != "stream_interrupted" {
		t.Error("an unknown error must be a generic code")
	}
}

func TestSplitQualifiedName(t *testing.T) {
	if s, n := splitQualifiedName("public.a.b"); s != "public" || n != "a.b" {
		t.Error(s, n)
	}
}
