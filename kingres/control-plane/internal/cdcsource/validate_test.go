// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcsource

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

func TestValidateRefusesAMemberOutsideTheContract(t *testing.T) {
	good := func() Input {
		return Input{SourceInput: cdcstore.SourceInput{Name: "s1", Kind: "mysql", Host: "db.example.org", Port: 3306, Database: "app", User: "mirror", SSLMode: "verify-full"},
			Secrets: Secrets{SecretPassword: []byte("pw")}}
	}
	if errs := good().validate(true); len(errs) != 0 {
		t.Fatalf("a valid input is refused: %v", errs)
	}
	cases := map[string]struct {
		edit  func(*Input)
		field string
	}{
		"upper case name":   {func(in *Input) { in.Name = "Bad Name" }, "/name"},
		"64 character name": {func(in *Input) { in.Name = strings.Repeat("a", 64) }, "/name"},
		"long host":         {func(in *Input) { in.Host = strings.Repeat("h", 254) }, "/host"},
		"long database":     {func(in *Input) { in.Database = strings.Repeat("d", 129) }, "/databaseName"},
		"long user":         {func(in *Input) { in.User = strings.Repeat("u", 129) }, "/userName"},
		"long password":     {func(in *Input) { in.Secrets = Secrets{SecretPassword: []byte(strings.Repeat("p", 1025))} }, "/password"},
	}
	for what, c := range cases {
		in := good()
		c.edit(&in)
		errs := in.validate(true)
		if len(errs) != 1 || errs[0].Field != c.field {
			t.Errorf("%s: %v", what, errs)
		}
	}
	// the name is only checked at create: an update does not carry it
	in := good()
	in.Name = ""
	if errs := in.validate(false); len(errs) != 0 {
		t.Errorf("an update without a name: %v", errs)
	}
}
