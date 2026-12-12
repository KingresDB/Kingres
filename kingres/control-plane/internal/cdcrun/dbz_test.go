// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"bytes"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

func TestStreamOrdersRiseAboveSnapshotOrders(t *testing.T) {
	snap := SnapshotOrder(cce.KindMySQL, 1<<40)
	st := StreamOrder(cce.KindMySQL, 1)
	if bytes.Compare(st, snap) <= 0 {
		t.Fatal("a stream order must be above every snapshot order")
	}
	if bytes.Compare(StreamOrder(cce.KindMySQL, 2), st) <= 0 {
		t.Fatal("not rising")
	}
	if n, stream, ok := orderCounter(st); !ok || !stream || n != 1 {
		t.Fatalf("%d %v %v", n, stream, ok)
	}
	if n, stream, ok := orderCounter(snap); !ok || stream || n != 1<<40 {
		t.Fatalf("%d %v %v", n, stream, ok)
	}
	// a real MySQL order of a source without GTID (file number in the first four bytes) is not a counter
	if _, _, ok := orderCounter([]byte{0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 1, 0}); ok {
		t.Fatal("a binlog order is not a counter")
	}
}

func TestStampGivesGTIDPositionsAnOrder(t *testing.T) {
	s := &DbzSession{kind: cce.KindMariaDB, streamNext: 5}
	p := cce.Position{Kind: cce.KindMariaDB, GTID: "0-1-9"}
	s.stamp(&p)
	q := cce.Position{Kind: cce.KindMariaDB, GTID: "0-1-10"}
	s.stamp(&q)
	if bytes.Compare(q.Order, p.Order) <= 0 || !bytes.Equal(s.LastOrder(), q.Order) {
		t.Fatalf("%x %x", p.Order, q.Order)
	}
	// a position with an order of its own keeps it
	r := cce.Position{Kind: cce.KindMySQL, Order: []byte{0, 0, 0, 3, 0, 0, 0, 0, 0, 0, 0, 9}}
	s.stamp(&r)
	if r.Order[3] != 3 {
		t.Fatal("changed a real order")
	}
}
