// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPlacePublications(t *testing.T) {
	tables := []Table{
		{Schema: "public", Name: "orders", Kind: KindHash},
		{Schema: "public", Name: "countries", Kind: KindReference},
		{Schema: "tenant", Name: "t1", Kind: KindSchema, Group: 2},
		{Schema: "public", Name: "audit", Kind: KindLocal, Group: 1},
		{Schema: "a", Name: "z", Kind: KindHash},
	}
	got, err := PlacePublications(tables, []int{0, 1, 2}, 1)
	if err != nil {
		t.Fatal(err)
	}
	names := func(g int) []string {
		var n []string
		for _, x := range got[g] {
			n = append(n, x.Schema+"."+x.Name)
		}
		return n
	}
	want := map[int][]string{
		0: {"a.z", "public.orders"},
		1: {"a.z", "public.audit", "public.countries", "public.orders"},
		2: {"a.z", "public.orders", "tenant.t1"},
	}
	for g, w := range want {
		if !reflect.DeepEqual(names(g), w) {
			t.Errorf("group %d: %v, want %v", g, names(g), w)
		}
	}
	// a reference table is on exactly one group
	n := 0
	for g := range got {
		for _, x := range got[g] {
			if x.Name == "countries" {
				n++
			}
		}
	}
	if n != 1 {
		t.Errorf("reference table on %d groups", n)
	}
}

func TestPlacePublicationsRefuses(t *testing.T) {
	ok := []Table{{Schema: "s", Name: "t", Kind: KindHash}}
	for name, f := range map[string]func() error{
		"map group unknown": func() error { _, e := PlacePublications(ok, []int{0, 1}, 5); return e },
		"group twice":       func() error { _, e := PlacePublications(ok, []int{0, 0}, 0); return e },
		"table twice":       func() error { _, e := PlacePublications(append(ok, ok...), []int{0}, 0); return e },
		"local group absent": func() error {
			_, e := PlacePublications([]Table{{Schema: "s", Name: "t", Kind: KindLocal, Group: 9}}, []int{0}, 0)
			return e
		},
		"kind unknown": func() error {
			_, e := PlacePublications([]Table{{Schema: "s", Name: "t", Kind: "x"}}, []int{0}, 0)
			return e
		},
	} {
		if f() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

const verifier = "SCRAM-SHA-256$4096:c2FsdHNhbHRzYWx0$c3RvcmVka2V5:c2VydmVya2V5"

func TestCreateRole(t *testing.T) {
	until := time.Date(2026, 12, 20, 8, 30, 0, 0, time.FixedZone("x", 3600))
	st, err := CreateRole(RoleSpec{ID: 7, Database: "app", SCRAMVerifier: verifier, ConnLimit: 9, ValidUntil: until,
		Tables: []Table{{Schema: "public", Name: "orders"}, {Schema: "public", Name: "a b"}, {Schema: "t", Name: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`DO $kr$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'kingres_xfer_7') THEN CREATE ROLE "kingres_xfer_7" LOGIN REPLICATION NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS CONNECTION LIMIT 9 VALID UNTIL '2026-12-20 07:30:00+00' PASSWORD '` + verifier + `'; ELSE ALTER ROLE "kingres_xfer_7" LOGIN REPLICATION NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS CONNECTION LIMIT 9 VALID UNTIL '2026-12-20 07:30:00+00' PASSWORD '` + verifier + `'; END IF; END $kr$`,
		`ALTER ROLE "kingres_xfer_7" SET kingres_shard.enable_routing = off`,
		`GRANT CONNECT ON DATABASE "app" TO "kingres_xfer_7"`,
		`GRANT USAGE ON SCHEMA "public" TO "kingres_xfer_7"`,
		`GRANT USAGE ON SCHEMA "t" TO "kingres_xfer_7"`,
		`GRANT SELECT ON TABLE "public"."orders", "public"."a b", "t"."x" TO "kingres_xfer_7"`,
	}
	if len(st) != len(want) {
		t.Fatalf("%d statements: %v", len(st), st)
	}
	for i := range want {
		if st[i].SQL != want[i] {
			t.Errorf("%d:\n got %s\nwant %s", i, st[i].SQL, want[i])
		}
	}
	for _, s := range st {
		if strings.Contains(strings.ToUpper(s.SQL), "GRANT SET") || strings.Contains(strings.ToUpper(s.SQL), "SUPERUSER ") && !strings.Contains(s.SQL, "NOSUPERUSER") {
			t.Errorf("forbidden statement: %s", s.SQL)
		}
	}
}

func TestCreateRoleRefusesAClearPassword(t *testing.T) {
	base := RoleSpec{ID: 1, Database: "d", SCRAMVerifier: verifier, ConnLimit: 1, ValidUntil: time.Now()}
	for _, v := range []string{"", "hunter2", "md5abcdef", "SCRAM-SHA-256$x", verifier + "'; DROP ROLE x; --", verifier + " "} {
		s := base
		s.SCRAMVerifier = v
		if _, err := CreateRole(s); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
	s := base
	s.ConnLimit = 0
	if _, err := CreateRole(s); err == nil {
		t.Error("no connection limit accepted")
	}
	s = base
	s.ValidUntil = time.Time{}
	if _, err := CreateRole(s); err == nil {
		t.Error("no end of life accepted")
	}
}

func TestCreateRoleQuotesHostileNames(t *testing.T) {
	st, err := CreateRole(RoleSpec{ID: 1, Database: `a"; DROP DATABASE x; --`, SCRAMVerifier: verifier, ConnLimit: 1, ValidUntil: time.Now(),
		Tables: []Table{{Schema: `s"`, Name: `t"; --`}}})
	if err != nil {
		t.Fatal(err)
	}
	if st[2].SQL != `GRANT CONNECT ON DATABASE "a""; DROP DATABASE x; --" TO "kingres_xfer_1"` {
		t.Errorf("database not quoted: %s", st[2].SQL)
	}
	if st[len(st)-1].SQL != `GRANT SELECT ON TABLE "s"""."t""; --" TO "kingres_xfer_1"` {
		t.Errorf("table not quoted: %s", st[len(st)-1].SQL)
	}
}

func TestConnectionLimit(t *testing.T) {
	if n, err := ConnectionLimit(3, 2); err != nil || n != 9 {
		t.Fatalf("%d %v", n, err)
	}
	for _, c := range [][2]int{{0, 2}, {3, -1}, {5000, 1}, {1, 65}} {
		if _, err := ConnectionLimit(c[0], c[1]); err == nil {
			t.Errorf("%v accepted", c)
		}
	}
}

func TestCreatePublication(t *testing.T) {
	st, err := CreatePublication(7, []Table{{Schema: "public", Name: "orders"}})
	if err != nil {
		t.Fatal(err)
	}
	want := `CREATE PUBLICATION "kingres_xfer_7" FOR TABLE "public"."orders" WITH (publish = 'insert, update, delete', publish_via_partition_root = true)`
	if st.SQL != want {
		t.Errorf("got %s", st.SQL)
	}
	if strings.Contains(st.SQL, "truncate") {
		t.Error("truncate is published")
	}
	if _, err := CreatePublication(7, nil); err == nil {
		t.Error("an empty publication was made")
	}
}

func TestCreateSlotByMajor(t *testing.T) {
	s, err := CreateSlot(7, 1, 18, true)
	if err != nil || !strings.Contains(s.SQL, "$2") || !reflect.DeepEqual(s.Args, []any{"kingres_xfer_7_g1", true}) {
		t.Fatalf("18: %+v %v", s, err)
	}
	s, err = CreateSlot(7, 1, 16, false)
	if err != nil || strings.Contains(s.SQL, "$2") || len(s.Args) != 1 {
		t.Fatalf("16: %+v %v", s, err)
	}
	if _, err := CreateSlot(7, 1, 16, true); err == nil {
		t.Error("failover on 16 was silently downgraded")
	}
}

func TestAbandonStatementsOnTheGroups(t *testing.T) {
	d, _ := DisableRole(7)
	if !strings.Contains(d[0].SQL, `ALTER ROLE "kingres_xfer_7" NOLOGIN`) || !strings.Contains(d[0].SQL, "IF EXISTS") || d[1].Args[0] != "kingres_xfer_7" {
		t.Errorf("%+v", d)
	}
	sl := DropSlot("pg_16400_sync_1_2")
	if len(sl) != 2 || !strings.Contains(sl[0].SQL, "pg_terminate_backend") || !strings.Contains(sl[1].SQL, "pg_drop_replication_slot") || sl[1].Args[0] != "pg_16400_sync_1_2" {
		t.Errorf("%+v", sl)
	}
	if strings.Contains(sl[1].SQL, "pg_16400") {
		t.Error("slot name written into the text")
	}
	o, err := DropObjects(7, "app")
	if err != nil || len(o) != 2 || !strings.HasPrefix(o[0].SQL, "DROP PUBLICATION IF EXISTS") || !strings.Contains(o[1].SQL, "IF EXISTS (SELECT 1 FROM pg_catalog.pg_roles") || !strings.Contains(o[1].SQL, "DROP ROLE") {
		t.Fatalf("%+v %v", o, err)
	}
	if _, err := DisableRole(0); err == nil {
		t.Error("id 0 accepted")
	}
}

// A role of another transfer whose name starts with this transfer's is not this transfer's (review L3).
func TestRoleOfTransferIsExactNotAPrefix(t *testing.T) {
	for name, want := range map[string]bool{
		"kingres_xfer_1": true, "kingres_xfer_1_r2": true, "kingres_xfer_1_r12": true,
		"kingres_xfer_12": false, "kingres_xfer_100_r2": false, "kingres_xfer_1_r": false, "kingres_xfer_1_rx": false, "kingres_xfer_2": false, "x": false,
	} {
		if got := RoleOfTransfer(1, name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if _, err := DropRoleSafe(1, "kingres_xfer_12", "app"); err == nil {
		t.Error("DropRoleSafe took the role of transfer 12 for transfer 1's")
	}
	if _, err := DisableRoleNamed(1, "kingres_xfer_100_r2"); err == nil {
		t.Error("DisableRoleNamed took the role of transfer 100 for transfer 1's")
	}
	if _, err := CreateRole(RoleSpec{ID: 1, Role: "kingres_xfer_12", Database: "d", SCRAMVerifier: verifier, ConnLimit: 1, ValidUntil: time.Now()}); err == nil {
		t.Error("CreateRole took the role of transfer 12 for transfer 1's")
	}
}

// The statement that makes a role also sets the password when the role exists, so a step that is run again never stops at 42710 (review M4) and the role has the
// password of the run that holds the secret (review M1).
func TestCreateRoleStatementSetsThePasswordOfARoleThatExists(t *testing.T) {
	st, err := CreateRole(RoleSpec{ID: 7, Database: "app", SCRAMVerifier: verifier, ConnLimit: 9, ValidUntil: time.Now(), Tables: []Table{{Schema: "public", Name: "o"}}})
	if err != nil {
		t.Fatal(err)
	}
	s := st[0].SQL
	if !strings.Contains(s, "IF NOT EXISTS") || strings.Count(s, "PASSWORD '"+verifier+"'") != 2 || !strings.Contains(s, "ELSE ALTER ROLE") {
		t.Errorf("%s", s)
	}
}
