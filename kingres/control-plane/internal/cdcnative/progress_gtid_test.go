// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// The progress row of a MySQL mirror with GTID holds the executed set: it grows by the GTID of each transaction, a heartbeat's set is a union, the snapshot's transactions
// (no GTID) leave it alone, and the order is the last position's.
func TestAdvanceAddsTheGTIDToTheExecutedSet(t *testing.T) {
	const u = "3e11fa47-71ca-11e1-9e33-c80aa9429562"
	s := MirrorStore{MirrorID: 1}
	p := applier.Progress{Position: cce.Position{Kind: cce.KindMySQL, Order: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 3}}}
	p = s.Advance(p, cce.Position{Kind: cce.KindMySQL, Order: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 4}})
	if p.Position.GTID != "" || p.Seq != 1 {
		t.Fatalf("a snapshot transaction adds nothing: %+v", p)
	}
	p = s.Advance(p, cce.Position{Kind: cce.KindMySQL, Order: []byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1}, GTID: u + ":1"})
	p = s.Advance(p, cce.Position{Kind: cce.KindMySQL, Order: []byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 2}, GTID: u + ":2"})
	if p.Position.GTID != u+":1-2" || string(p.Position.Order[:4]) != "\x00\x00\x00\x01" || p.Seq != 3 {
		t.Fatalf("got %+v", p)
	}
	p = s.Advance(p, cce.Position{Kind: cce.KindMySQL, Order: []byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 3}, GTID: u + ":1-5"}) // an idle heartbeat
	if p.Position.GTID != u+":1-5" {
		t.Fatalf("got %+v", p)
	}
	// and the replay of an applied transaction is dropped by the filter
	rest, skipped, err := applier.Filter(p, []*cce.Txn{{Position: cce.Position{Kind: cce.KindMySQL, GTID: u + ":4"}}, {Position: cce.Position{Kind: cce.KindMySQL, GTID: u + ":6"}}})
	if err != nil || skipped != 1 || len(rest) != 1 {
		t.Fatalf("skipped %d rest %d %v", skipped, len(rest), err)
	}
}
