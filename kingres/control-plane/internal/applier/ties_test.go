// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package applier

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// Review rev25mir H2: two Oracle transactions that commit at one SCN, applied in two groups, with a restart between that sends both again: the first one must not be applied twice.
func TestTiesAtAnEqualOrderSurviveARestart(t *testing.T) {
	scn := []byte{0, 0, 0, 0, 0, 0, 0, 9}
	mk := func(id string, order []byte) *cce.Txn {
		return &cce.Txn{ID: id, Final: true, Position: cce.Position{Kind: cce.KindOracle, Order: order}}
	}
	a, b, c := mk("A", scn), mk("B", scn), mk("C", []byte{0, 0, 0, 0, 0, 0, 0, 10})
	prog := Progress{Position: cce.Position{Kind: cce.KindOracle, Order: []byte{0, 0, 0, 0, 0, 0, 0, 5}}}
	step := func(group []*cce.Txn) (applied []string) {
		rest, _, err := Filter(prog, group)
		if err != nil {
			t.Fatal(err)
		}
		if len(rest) == 0 {
			return nil
		}
		next := Progress{Position: rest[len(rest)-1].Position}
		next.Position.Ties = cce.NextTies(prog.Position, rest)
		prog = next
		for _, r := range rest {
			applied = append(applied, r.ID)
		}
		return applied
	}
	if got := step([]*cce.Txn{a}); len(got) != 1 {
		t.Fatalf("group 1 applied %v", got)
	}
	// the position is stored and read back the way the progress row does it: only the order and the ties survive
	prog.Position = cce.Position{Kind: cce.KindOracle, Order: prog.Position.Order, Ties: prog.Position.Ties}
	if got := step([]*cce.Txn{a, b}); len(got) != 1 || got[0] != "B" {
		t.Fatalf("after the restart only B is new: %v", got)
	}
	if got := step([]*cce.Txn{a, b}); len(got) != 0 {
		t.Fatalf("both are applied: %v", got)
	}
	if got := step([]*cce.Txn{b, c}); len(got) != 1 || got[0] != "C" {
		t.Fatalf("a higher order is new: %v", got)
	}
	if len(prog.Position.Ties) != 1 || prog.Position.Ties[0] != "C" {
		t.Fatalf("a higher order starts the ties again: %v", prog.Position.Ties)
	}
}

func TestNextTiesIsNilForOtherKinds(t *testing.T) {
	g := []*cce.Txn{{ID: "x", Position: cce.PostgresPosition(7)}}
	if cce.NextTies(cce.PostgresPosition(1), g) != nil {
		t.Fatal("only Oracle and Db2 have ties")
	}
}

func TestAnEventOfAnUnannouncedStructureIsNotAPlanError(t *testing.T) {
	p := &Planner{Tables: map[int]*Table{}}
	tx := &cce.Txn{Final: true, Events: []cce.Event{{Op: cce.OpInsert, StructureID: 9}}}
	_, err := p.Plan([]*cce.Txn{tx})
	if !errors.Is(err, ErrNotAnnounced) || errors.Is(err, ErrPlan) {
		t.Fatalf("got %v", err)
	}
}

// p25cut: MySQL without GTID. A transaction is placed at the binary log position of its BEGIN; the heartbeat that the connector fires at the first event after an idle
// time (the GTID event of the next transaction) is placed at the end of that event, which is the BEGIN of the transaction. The heartbeat is applied first and must not
// make the transaction look applied (the first row of a writer went missing at the cutover trial of the MySQL mirror).
func TestAHeartbeatAtTheBeginOfTheNextTransactionDoesNotCoverIt(t *testing.T) {
	order := func(pos uint64) []byte {
		b := make([]byte, 12)
		b[3] = 3 // binary log file 3
		for i := 0; i < 8; i++ {
			b[11-i] = byte(pos >> (8 * i))
		}
		return b
	}
	mk := func(id string, pos uint64) *cce.Txn {
		return &cce.Txn{ID: id, Final: true, Position: cce.Position{Kind: cce.KindMySQL, Order: order(pos)}}
	}
	prog := Progress{Position: cce.Position{Kind: cce.KindMySQL, Order: order(210448)}}
	step := func(group ...*cce.Txn) (applied []string) {
		rest, _, err := Filter(prog, group)
		if err != nil {
			t.Fatal(err)
		}
		if len(rest) == 0 {
			return nil
		}
		next := Progress{Position: rest[len(rest)-1].Position}
		next.Position.Ties = cce.NextTies(prog.Position, rest)
		prog = next
		// the progress row keeps the order, the ties and the token only
		prog.Position = cce.Position{Kind: cce.KindMySQL, Order: next.Position.Order, Ties: next.Position.Ties}
		for _, r := range rest {
			applied = append(applied, r.ID)
		}
		return applied
	}
	hb := mk("heartbeat", 210626)
	w1 := mk("file=mysql-bin.000003,pos=210626", 210626)
	w2 := mk("file=mysql-bin.000003,pos=210911", 210911)
	if got := step(hb); len(got) != 1 {
		t.Fatalf("the heartbeat is applied: %v", got)
	}
	if got := step(w1); len(got) != 1 {
		t.Fatalf("the transaction at the heartbeat's position was dropped as covered: %v", got)
	}
	// a restart resumes at the BEGIN of the last transaction and sends it again: it is applied already
	if got := step(w1, w2); len(got) != 1 || got[0] != w2.ID {
		t.Fatalf("after the restart only the next one is new: %v", got)
	}
	// the same inside one group, and a replay of the whole group
	prog = Progress{Position: cce.Position{Kind: cce.KindMySQL, Order: order(210448)}}
	if got := step(hb, w1); len(got) != 2 {
		t.Fatalf("a heartbeat and a transaction at one position in one group: %v", got)
	}
	if got := step(hb, w1); len(got) != 0 {
		t.Fatalf("the replay of the group is covered: %v", got)
	}
	if len(prog.Position.Ties) != 2 {
		t.Fatalf("the ties hold what was applied at the order: %v", prog.Position.Ties)
	}
}
