// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package applier

import (
	"context"
	"io"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// memSpool serves events like the disk spool of a large transaction: one at a time, a fresh stream per Open, counting the opens.
type memSpool struct {
	evs   []cce.Event
	opens int
}

type memStream struct {
	evs []cce.Event
	i   int
}

func (m *memSpool) Open() (cce.EventStream, error) { m.opens++; return &memStream{evs: m.evs}, nil }
func (m *memSpool) Len() int                       { return len(m.evs) }
func (m *memSpool) Release() error                 { return nil }
func (s *memStream) Close() error                  { return nil }
func (s *memStream) Next() (cce.Event, error) {
	if s.i >= len(s.evs) {
		return cce.Event{}, io.EOF
	}
	e := s.evs[s.i]
	s.i++
	return e, nil
}

func spooledTxn(lsn, seq uint64, sp *memSpool) *cce.Txn {
	return &cce.Txn{ID: itoa(int64(seq)), Position: cce.PostgresPosition(lsn), Seq: seq, Spooled: sp, Final: true}
}

func TestPlanReadsASpooledTransactionLikeAnOrdinaryOne(t *testing.T) {
	evs := []cce.Event{
		{Op: cce.OpInsert, StructureID: 1, Ord: 0, After: row("1", "a", "b")},
		{Op: cce.OpUpdate, StructureID: 1, Ord: 1, After: row("1", "a2", "b")},
		{Op: cce.OpInsert, StructureID: 1, Ord: 2, After: row("2", "x", "y")},
		{Op: cce.OpDelete, StructureID: 1, Ord: 3, Before: row("2", "x", "y")},
	}
	sp := &memSpool{evs: evs}
	p := &Planner{Tables: map[int]*Table{1: tbl(PathNet)}}
	ss, err := p.Plan([]*cce.Txn{spooledTxn(10, 1, sp)})
	if err != nil {
		t.Fatal(err)
	}
	want, err := (&Planner{Tables: map[int]*Table{1: tbl(PathNet)}}).Plan([]*cce.Txn{{Events: evs, Final: true}})
	if err != nil {
		t.Fatal(err)
	}
	if kinds(ss) != kinds(want) || kinds(ss) == "" || len(ss) != len(want) || ss[0].Rows != want[0].Rows {
		t.Fatalf("a spooled transaction plans as the ordinary one: %q %+v, wanted %q", kinds(ss), ss, kinds(want))
	}
	if sp.opens != 1 {
		t.Fatalf("the spool is opened once per read, got %d", sp.opens)
	}
	// a retry reads the spool again from the start
	if _, err := p.Plan([]*cce.Txn{spooledTxn(10, 1, sp)}); err != nil || sp.opens != 2 {
		t.Fatalf("second read: err %v opens %d", err, sp.opens)
	}
}

func TestLoopAppliesASpooledTransaction(t *testing.T) {
	f := newFake(100, 3)
	sp := &memSpool{evs: []cce.Event{
		{Op: cce.OpInsert, StructureID: 1, Ord: 0, After: row("1", "a", "b")},
		{Op: cce.OpInsert, StructureID: 1, Ord: 1, After: row("2", "c", "d")},
	}}
	src := &fakeSource{items: []cce.Item{spooledTxn(110, 1, sp)}}
	l := newLoop(f, src)
	if err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.lsn != 110 || len(src.acks) == 0 || src.acks[len(src.acks)-1] != 1 {
		t.Fatalf("lsn %d acks %v", f.lsn, src.acks)
	}
}
