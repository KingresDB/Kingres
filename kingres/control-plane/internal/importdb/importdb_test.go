// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package importdb

import (
	"context"
	"reflect"
	"sort"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

const priv = Prefix + "15_a8ad1b646370"

// The walks over the databases leave out the private database of an import, and nothing else: a database that a client made under the prefix, that carries the
// comment of a task under another name, or that is not owned by the service role is a database like any other.
func TestIsPrivate(t *testing.T) {
	for _, tc := range []struct {
		name, comment string
		owned         bool
		want          bool
	}{
		{priv, Marker(priv), true, true},
		// the forged marker: the name and the comment can be written by a role with CREATEDB, the owner cannot
		{priv, Marker(priv), false, false},
		{priv, "", true, false},
		{priv, "", false, false},
		{priv, Marker(Prefix + "16_a8ad1b646370"), true, false},
		{priv, "kingres-import:", true, false},
		{priv, Marker(priv) + " ", true, false},
		{priv, "KINGRES-IMPORT:15_a8ad1b646370", true, false},
		{"src", Marker(priv), true, false},
		{"dil_base", "", true, false},
		{"kingres_system", "", true, false},
		// the final name after the rename keeps the marker until the last server has it: it is a database of the client by then
		{"dif_x", Marker(priv), true, false},
	} {
		if got := IsPrivate(tc.name, tc.comment, tc.owned); got != tc.want {
			t.Errorf("IsPrivate(%q, %q, %v) = %v, want %v", tc.name, tc.comment, tc.owned, got, tc.want)
		}
	}
}

// List runs the query of every walk on a real instance: the private database that the service role made and marked is left out, and so is nothing else (the one
// that a role with CREATEDB made under the same name and marker, the one that has the prefix and no marker, the one that has the marker of another name).
func TestListOnARealInstance(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	ctx := context.Background()
	forged := Prefix + "16_0123456789ab"
	unmarked := Prefix + "17_0123456789ab"
	wrongMarker := Prefix + "18_0123456789ab"
	for _, q := range []string{
		"create role tenant login createdb",
		"create database " + priv,
		"comment on database " + priv + " is '" + Marker(priv) + "'",
		"create database " + forged + " owner tenant",
		"comment on database " + forged + " is '" + Marker(forged) + "'",
		"create database " + unmarked,
		"create database " + wrongMarker,
		"comment on database " + wrongMarker + " is '" + Marker(priv) + "'",
		"create database shop",
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	got, err := List(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	// the order is the collation of the instance, so the names are compared as a set
	want := []string{forged, unmarked, wrongMarker, "postgres", "shop"}
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %v, want %v", got, want)
	}
}

// ListAll puts the private database apart, and List is ListAll without it: the read-only check of a drain counts the private databases, the walks that change
// something do not visit them.
func TestListAllNamesThePrivateDatabases(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	ctx := context.Background()
	other := Prefix + "22_0123456789ab"
	for _, q := range []string{
		"create database " + priv, "comment on database " + priv + " is '" + Marker(priv) + "'",
		"create database " + other, "comment on database " + other + " is '" + Marker(other) + "'",
		"create database shop",
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	names, private, err := ListAll(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(private)
	want := []string{priv, other}
	sort.Strings(want)
	if !reflect.DeepEqual(private, want) {
		t.Fatalf("private = %v, want %v", private, want)
	}
	for _, n := range names {
		if n == priv || n == other {
			t.Fatalf("the public list has a private database: %v", names)
		}
	}
	if len(names) != 2 { // postgres and shop
		t.Fatalf("names = %v", names)
	}
}

// The four private prefixes: each has its own marker, a database is private under its own marker only, and a name of a client never starts with one of them.
func TestFourPrefixesEachWithItsOwnMarker(t *testing.T) {
	want := map[string]string{
		Prefix:         "kingres-import:",
		ClonePrefix:    "kingres-clone:",
		SnapshotPrefix: "kingres-snap:",
		TransferPrefix: "kingres-transfer:",
	}
	if got := Prefixes(); len(got) != 4 {
		t.Fatalf("Prefixes() = %v", got)
	}
	for _, p := range Prefixes() {
		name := p + "31_a8ad1b646370"
		if m := Marker(name); m != want[p]+"31_a8ad1b646370" {
			t.Errorf("Marker(%q) = %q", name, m)
		}
		if !HasPrefix(name) || !IsPrivate(name, Marker(name), true) {
			t.Errorf("%q is a private database under its own marker and the service role", name)
		}
		// not owned by the service role, the empty comment, and the marker of another kind are all refused
		if IsPrivate(name, Marker(name), false) || IsPrivate(name, "", true) {
			t.Errorf("%q is private without its owner or its marker", name)
		}
		for _, other := range Prefixes() {
			if other != p && IsPrivate(name, Marker(other+"31_a8ad1b646370"), true) {
				t.Errorf("%q is private under the marker of %q", name, other)
			}
		}
	}
	for _, n := range []string{"kingres_clone", "kingres_snap", "kingres_transfer", "kingres_import", "kingres_system", "shop", "kingres_clones_1", "snap_kingres_1"} {
		if HasPrefix(n) || IsPrivate(n, Marker(n), true) {
			t.Errorf("%q must not be private", n)
		}
	}
	// the names that earlier versions made keep their marker
	if Marker(priv) != "kingres-import:15_a8ad1b646370" {
		t.Errorf("the marker of an import changed: %q", Marker(priv))
	}
}

// List leaves out the private database of every kind, and only the ones that the service role made and marked.
func TestListLeavesOutEveryKindOfPrivateDatabase(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	ctx := context.Background()
	qs := []string{"create role tenant login createdb", "create database shop"}
	var private, ordinary []string
	for i, p := range Prefixes() {
		good := p + "4" + string(rune('0'+i)) + "_0123456789ab"
		forged := p + "5" + string(rune('0'+i)) + "_0123456789ab"
		unmarked := p + "6" + string(rune('0'+i)) + "_0123456789ab"
		qs = append(qs,
			"create database "+good, "comment on database "+good+" is '"+Marker(good)+"'",
			"create database "+forged+" owner tenant", "comment on database "+forged+" is '"+Marker(forged)+"'",
			"create database "+unmarked)
		private = append(private, good)
		ordinary = append(ordinary, forged, unmarked)
	}
	for _, q := range qs {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	names, got, err := ListAll(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	sort.Strings(private)
	if !reflect.DeepEqual(got, private) {
		t.Fatalf("private = %v, want %v", got, private)
	}
	sort.Strings(names)
	want := append([]string{"postgres", "shop"}, ordinary...)
	sort.Strings(want)
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
}
