// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cce

import (
	"errors"
	"testing"
)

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

// Review rev25mir M8: a transaction with no GTID and no order is never taken for applied.
func TestCoveredRefusesATransactionWithNoPosition(t *testing.T) {
	p := Position{Kind: KindMySQL, GTID: "uuid:1-5", Order: []byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 9}}
	if c, err := Covered(p, Position{Kind: KindMySQL}, "x"); c || !errors.Is(err, ErrNoPosition) {
		t.Fatalf("%v %v", c, err)
	}
	if c, err := Covered(p, Position{Kind: KindMySQL, Order: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 3}}, "x"); err != nil || !c {
		t.Fatalf("a snapshot order is below the stream: %v %v", c, err)
	}
}

// p25cut: MySQL without GTID. An equal order is covered only for an id that was applied there (a heartbeat at the BEGIN of the next transaction shares its order).
func TestCoveredMySQLWithoutGTIDTiesAtAnEqualOrder(t *testing.T) {
	at := func(pos byte) []byte { return []byte{0, 0, 0, 3, 0, 0, 0, 0, 0, 0, 0, pos} }
	p := Position{Kind: KindMySQL, Order: at(9), Ties: []string{"a"}}
	for _, c := range []struct {
		pos  byte
		id   string
		want bool
	}{{8, "x", true}, {9, "a", true}, {9, "b", false}, {10, "a", false}} {
		got, err := Covered(p, Position{Kind: KindMySQL, Order: at(c.pos)}, c.id)
		if err != nil || got != c.want {
			t.Errorf("pos %d id %s: got %v (%v), want %v", c.pos, c.id, got, err, c.want)
		}
	}
	group := []*Txn{{ID: "b", Position: Position{Kind: KindMySQL, Order: at(9)}}}
	if ties := NextTies(p, group); len(ties) != 2 || ties[0] != "a" || ties[1] != "b" {
		t.Errorf("ties at the same order are added: %v", ties)
	}
	if NextTies(p, []*Txn{{ID: "g", Position: Position{Kind: KindMySQL, GTID: "u:1-3", Order: at(9)}}}) != nil {
		t.Error("a position with a GTID has no ties")
	}
}

// p25cut: the other kinds with the sequence heartbeat then transaction at the same place. Oracle and Db2 have ties, MariaDB and MySQL with GTID compare the executed
// set (a heartbeat carries the set without the transaction that has only begun), so a transaction after a heartbeat is never covered by it.
func TestAHeartbeatNeverCoversTheTransactionAfterItForOtherKinds(t *testing.T) {
	for _, k := range []Kind{KindOracle, KindDB2} {
		hb := Position{Kind: k, Order: []byte{7}}
		hb.Ties = NextTies(Position{Kind: k}, []*Txn{{ID: "heartbeat", Position: hb}})
		if c, err := Covered(hb, Position{Kind: k, Order: []byte{7}}, "txn"); err != nil || c {
			t.Errorf("%s: a transaction at the heartbeat's order is covered: %v %v", k, c, err)
		}
	}
	mariaHB := Position{Kind: KindMariaDB, GTID: "0-1-5"}
	if c, err := Covered(mariaHB, Position{Kind: KindMariaDB, GTID: "0-1-6"}, "0-1-6"); err != nil || c {
		t.Errorf("mariadb: the next GTID is covered by the set before it: %v %v", c, err)
	}
	if c, err := Covered(mariaHB, Position{Kind: KindMariaDB, GTID: "0-1-5"}, "0-1-5"); err != nil || !c {
		t.Errorf("mariadb: an applied GTID is covered: %v %v", c, err)
	}
	mysqlHB := Position{Kind: KindMySQL, GTID: "3E11FA47-71CA-11E1-9E33-C80AA9429562:1-5"}
	if c, err := Covered(mysqlHB, Position{Kind: KindMySQL, GTID: "3E11FA47-71CA-11E1-9E33-C80AA9429562:6"}, "x"); err != nil || c {
		t.Errorf("mysql gtid: the next GTID is covered: %v %v", c, err)
	}
}
