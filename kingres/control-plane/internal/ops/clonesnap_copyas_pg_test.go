// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"testing"
)

// A role may copy a database (a snapshot, a clone, the going back) only when it can act as the owner (INHERIT or SET) and has CREATEDB, or is a superuser. A kingres_admin
// that only has the ADMIN OPTION on the owner, which is what the control plane gives it for a role of the API, cannot read the database and so may not copy it, until it is
// granted the owner with INHERIT or SET.
func TestIntegrationOnlyARoleThatCanActAsTheOwnerMayCopyTheDatabase(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	for _, s := range []string{
		`CREATE ROLE kingres_admin NOLOGIN`,
		`CREATE ROLE own LOGIN CREATEDB`, `CREATE ROLE own2 LOGIN CREATEDB`,
		`CREATE DATABASE shop OWNER own`,
		// what createRole made: kingres_admin administers the role, and cannot act as it
		`GRANT own TO kingres_admin WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`,
		`GRANT own2 TO kingres_admin WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`,
		`CREATE ROLE adm LOGIN CREATEDB`, `GRANT kingres_admin TO adm`,
		`CREATE ROLE adm_nodb LOGIN`, `GRANT kingres_admin TO adm_nodb`,
		`CREATE ROLE adm_inh LOGIN CREATEDB`, `GRANT own TO adm_inh WITH INHERIT TRUE, SET FALSE`, `GRANT own2 TO adm_inh WITH INHERIT TRUE, SET FALSE`,
		`CREATE ROLE adm_set LOGIN CREATEDB`, `GRANT own TO adm_set WITH INHERIT FALSE, SET TRUE`,
		`CREATE ROLE plain LOGIN CREATEDB`,
		`CREATE ROLE user_of_own LOGIN CREATEDB`, `GRANT own TO user_of_own`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	for _, tc := range []struct {
		name, actor, newOwner string
		want                  bool
	}{
		{"the owner", "own", "", true},
		{"an administrator of the owner with CREATEDB (ADMIN OPTION only)", "adm", "", false},
		{"an administrator that was granted the owner with INHERIT", "adm_inh", "", true},
		{"a role that can only SET ROLE to the owner", "adm_set", "", true},
		{"an administrator of the owner without CREATEDB", "adm_nodb", "", false},
		{"CREATEDB and nothing else", "plain", "", false},
		{"a role that can use the owner", "user_of_own", "", true},
		{"a clone for an owner that the role can act as", "adm_inh", "own2", true},
		{"a clone for an owner that the administrator only administers", "adm", "own2", false},
		{"a clone for an owner that the role cannot act as", "user_of_own", "own2", false},
		{"a clone for an owner that does not exist", "adm", "nobody", false},
		{"a role that does not exist", "ghost", "", false},
	} {
		got, err := o.mayCopyAs(ctx, tc.actor, "shop", tc.newOwner)
		if err != nil || got != tc.want {
			t.Errorf("%s: %v %v, want %v", tc.name, got, err, tc.want)
		}
	}
}
