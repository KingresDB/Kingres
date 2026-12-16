// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func TestValidateMirrorCreateAnswersWhatTheTableWouldRefuse(t *testing.T) {
	good := api.CdcMirrorCreate{Name: "m-1", SourceID: 1, DatabaseName: "app"}
	if errs := validateMirrorCreate(good); len(errs) != 0 {
		t.Fatalf("a valid body is refused: %v", errs)
	}
	cases := []struct {
		what  string
		edit  func(*api.CdcMirrorCreate)
		field string
	}{
		{"upper case name", func(r *api.CdcMirrorCreate) { r.Name = "Bad Name" }, "/name"},
		{"empty name", func(r *api.CdcMirrorCreate) { r.Name = "" }, "/name"},
		{"64 character name", func(r *api.CdcMirrorCreate) { r.Name = strings.Repeat("a", 64) }, "/name"},
		{"empty database", func(r *api.CdcMirrorCreate) { r.DatabaseName = "" }, "/databaseName"},
		{"64 character database", func(r *api.CdcMirrorCreate) { r.DatabaseName = strings.Repeat("d", 64) }, "/databaseName"},
		{"unknown table kind", func(r *api.CdcMirrorCreate) { r.Tables = []api.CdcMirrorTableSpec{{Kind: "sharded"}} }, "/tables/0/kind"},
	}
	for _, c := range cases {
		r := good
		c.edit(&r)
		errs := validateMirrorCreate(r)
		if len(errs) != 1 || errs[0].Field != c.field {
			t.Errorf("%s: %v", c.what, errs)
		}
	}
}
