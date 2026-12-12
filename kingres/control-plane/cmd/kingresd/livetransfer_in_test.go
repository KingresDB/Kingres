// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

func TestInRecordRequestKeepsTheEffectiveChoices(t *testing.T) {
	r := liveInRecord{ID: 3, Database: "landed", ConnectionID: 9, Options: liveInOptions{Acknowledge: []string{"insert_only:public.nk"}, SourcePublication: "mypub",
		Tables: []livetransfer.InTableReport{
			{Schema: "public", Name: "a", Kind: "distributed", Proposal: &livetransfer.InTableChoice{Schema: "public", Name: "a", Kind: "distributed", Distribution: &livetransfer.InDistribution{Column: "id"}, Ledger: livetransfer.LedgerAppendOnly}},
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
	if req.Tables[0].Ledger != livetransfer.LedgerAppendOnly {
		t.Errorf("the ledger mode is lost: the recheck would give another digest than the start: %+v", req.Tables[0])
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

func TestPublicationNamesOfAnIncomingTransfer(t *testing.T) {
	keyed := livetransfer.InTableReport{Schema: "public", Name: "a", HasKey: true}
	keyless := livetransfer.InTableReport{Schema: "public", Name: "b"}
	gone := livetransfer.InTableReport{Schema: "public", Name: "c", State: "excluded"}
	cases := []struct {
		name string
		r    liveInRecord
		want string
	}{
		{"own, keyed only", liveInRecord{ID: 7, Options: liveInOptions{Tables: []livetransfer.InTableReport{keyed, gone}}}, "kingres_xfer_7"},
		{"own, both", liveInRecord{ID: 7, Options: liveInOptions{Tables: []livetransfer.InTableReport{keyed, keyless}}}, "kingres_xfer_7,kingres_xfer_7_i"},
		{"own, keyless only: no publication that does not exist", liveInRecord{ID: 7, Options: liveInOptions{Tables: []livetransfer.InTableReport{keyless}}}, "kingres_xfer_7_i"},
		{"the administrator's publication is the one that is read (review H3)", liveInRecord{ID: 7, Options: liveInOptions{SourcePublication: "mypub", Tables: []livetransfer.InTableReport{keyed, keyless}}}, "mypub"},
	}
	for _, c := range cases {
		if got := strings.Join(c.r.publicationNames(), ","); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
		cmd, err := livetransfer.StartReplicationCommand(c.r.ID, 0x10, c.r.publicationNames()...)
		if err != nil || !strings.Contains(cmd, "publication_names '"+c.want+"'") {
			t.Errorf("%s: %s %v", c.name, cmd, err)
		}
	}
}
