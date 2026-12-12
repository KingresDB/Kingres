// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cce

import "testing"

func TestKeyAndDigest(t *testing.T) {
	s := &Structure{Table: TableName{"public", "t"}, Columns: []Column{{Name: "b", KeyOrdinal: 2}, {Name: "x"}, {Name: "a", KeyOrdinal: 1}}}
	if k := s.Key(); len(k) != 2 || k[0] != 2 || k[1] != 0 {
		t.Fatalf("key order %v", k)
	}
	d1 := s.Digest()
	s.Columns[1].SourceType = "text"
	if d1 == s.Digest() {
		t.Fatal("the digest must change with a column's type")
	}
	if (&Structure{Columns: []Column{{Name: "x"}}}).Key() != nil {
		t.Fatal("a table without a key")
	}
}

func TestCovered(t *testing.T) {
	p := PostgresPosition(100)
	for _, c := range []struct {
		lsn  uint64
		want bool
	}{{99, true}, {100, true}, {101, false}} {
		got, err := Covered(p, PostgresPosition(c.lsn), "")
		if err != nil || got != c.want {
			t.Errorf("lsn %d: %v %v", c.lsn, got, err)
		}
	}
	o := Position{Kind: KindOracle, Order: []byte{5}, Ties: []string{"a"}}
	if c, _ := Covered(o, Position{Kind: KindOracle, Order: []byte{5}}, "a"); !c {
		t.Error("a tie that was applied is covered")
	}
	if c, _ := Covered(o, Position{Kind: KindOracle, Order: []byte{5}}, "b"); c {
		t.Error("a tie that was not applied is not covered")
	}
	if _, err := Covered(p, Position{Kind: KindOracle}, ""); err == nil {
		t.Error("kinds differ")
	}
	if lsn, ok := OrderLSN(LSNOrder(1<<40 + 7)); !ok || lsn != 1<<40+7 {
		t.Error("lsn round trip")
	}
}
