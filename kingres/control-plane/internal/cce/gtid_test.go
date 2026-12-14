// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cce

import "testing"

const (
	u1 = "3e11fa47-71ca-11e1-9e33-c80aa9429562"
	u2 = "4f22fb58-82db-22f2-aef4-d91bb853a673"
)

func TestMySQLSetUnionMergesAndCanonicalises(t *testing.T) {
	got, err := GTIDUnion(KindMySQL, u1+":1-5:7", u1+":6")
	if err != nil {
		t.Fatal(err)
	}
	if got != u1+":1-7" {
		t.Fatalf("got %s", got)
	}
	got, err = GTIDUnion(KindMySQL, u2+":3,\n"+u1+":1-2", u1+":4")
	if err != nil {
		t.Fatal(err)
	}
	if want := u1 + ":1-2:4," + u2 + ":3"; got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	// an upper case uuid is the same server
	if ok, _ := GTIDContains(KindMySQL, u1+":1-9", "3E11FA47-71CA-11E1-9E33-C80AA9429562:5"); !ok {
		t.Fatal("the uuid must compare in lower case")
	}
}

func TestMySQLContains(t *testing.T) {
	set := u1 + ":1-5:8-10," + u2 + ":1"
	for _, c := range []struct {
		sub  string
		want bool
	}{
		{u1 + ":3", true}, {u1 + ":6", false}, {u1 + ":8-10", true}, {u1 + ":5-8", false}, {u2 + ":1", true}, {u2 + ":2", false},
		{"", true}, {u1 + ":1-5," + u2 + ":1", true}, {u1 + ":1-5," + u2 + ":2", false},
		{"5f33ac69-93ec-33a3-b005-ea2cc964b784:1", false},
	} {
		got, err := GTIDContains(KindMySQL, set, c.sub)
		if err != nil || got != c.want {
			t.Errorf("%q: got %v %v want %v", c.sub, got, err, c.want)
		}
	}
	if ok, _ := GTIDContains(KindMySQL, "", u1+":1"); ok {
		t.Fatal("an empty set contains nothing")
	}
}

func TestMySQLSetRefusesGarbage(t *testing.T) {
	for _, s := range []string{"x", "abc:1", u1, u1 + ":0", u1 + ":5-3", u1 + ":a"} {
		if _, err := GTIDUnion(KindMySQL, "", s); err == nil {
			t.Errorf("%q must be refused", s)
		}
	}
}

func TestMariaDBSet(t *testing.T) {
	set := "0-1-100,1-2-7"
	for _, c := range []struct {
		sub  string
		want bool
	}{{"0-1-100", true}, {"0-1-99", true}, {"0-1-101", false}, {"1-2-7", true}, {"2-1-1", false}, {"0-5-50", true}, {"", true}} {
		got, err := GTIDContains(KindMariaDB, set, c.sub)
		if err != nil || got != c.want {
			t.Errorf("%q: got %v %v want %v", c.sub, got, err, c.want)
		}
	}
	got, err := GTIDUnion(KindMariaDB, set, "0-1-101,3-1-4")
	if err != nil || got != "0-1-101,1-2-7,3-1-4" {
		t.Fatalf("got %s %v", got, err)
	}
	// a lower sequence never moves a domain back
	got, _ = GTIDUnion(KindMariaDB, set, "0-1-5")
	if got != "0-1-100,1-2-7" {
		t.Fatalf("got %s", got)
	}
	if _, err := GTIDUnion(KindMariaDB, "", "1-2"); err == nil {
		t.Fatal("not a MariaDB GTID")
	}
}

func TestCoveredByTheExecutedSet(t *testing.T) {
	prog := Position{Kind: KindMySQL, GTID: u1 + ":1-5"}
	for _, c := range []struct {
		txn  Position
		want bool
	}{
		{Position{Kind: KindMySQL, GTID: u1 + ":5"}, true},
		{Position{Kind: KindMySQL, GTID: u1 + ":6"}, false},
		{Position{Kind: KindMySQL, GTID: u1 + ":1-5"}, true}, // a heartbeat that carries the set
		{Position{Kind: KindMySQL, GTID: u1 + ":1-9"}, false},
		{Position{Kind: KindMySQL, Order: []byte{0, 1}}, false}, // a snapshot position has no GTID: the order (progress has none)
	} {
		got, err := Covered(prog, c.txn, "")
		if err != nil || got != c.want {
			t.Errorf("%+v: got %v %v want %v", c.txn, got, err, c.want)
		}
	}
	m := Position{Kind: KindMariaDB, GTID: "0-1-10"}
	if ok, _ := Covered(m, Position{Kind: KindMariaDB, GTID: "0-1-10"}, ""); !ok {
		t.Fatal("applied already")
	}
	if ok, _ := Covered(m, Position{Kind: KindMariaDB, GTID: "0-1-11"}, ""); ok {
		t.Fatal("not applied yet")
	}
}

// A replay of every prefix of a stream is dropped and nothing else is (design section 25, unit (2)).
func TestReplayOfEveryPrefixIsSkipped(t *testing.T) {
	var gtids []string
	for i := 1; i <= 12; i++ {
		gtids = append(gtids, u1+":"+itoa(i))
	}
	for cut := 0; cut <= len(gtids); cut++ {
		prog := Position{Kind: KindMySQL}
		for _, g := range gtids[:cut] {
			s, err := GTIDUnion(KindMySQL, prog.GTID, g)
			if err != nil {
				t.Fatal(err)
			}
			prog.GTID = s
		}
		for i, g := range gtids {
			got, err := Covered(prog, Position{Kind: KindMySQL, GTID: g}, "")
			if err != nil || got != (i < cut) {
				t.Fatalf("cut %d txn %d: %v %v", cut, i, got, err)
			}
		}
	}
}

func itoa(i int) string {
	if i < 10 {
		return string(rune('0' + i))
	}
	return itoa(i/10) + string(rune('0'+i%10))
}
