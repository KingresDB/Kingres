// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package applier

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// A snapshot row is an upsert (design E3): the delete of its key is not counted, because the row may not be on the target yet; a delete of the stream is counted unless
// the table is being snapshotted (Lenient).
func TestSnapshotRowsAreUpserts(t *testing.T) {
	p := &Planner{Tables: map[int]*Table{1: tbl(PathNet)}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpRead, After: row("1", "a", "b")}, cce.Event{Op: cce.OpDelete, Before: row("2", "x", "y")})})
	if err != nil {
		t.Fatal(err)
	}
	if kinds(ss) != "ddc" || ss[0].Rows != 1 || ss[1].Rows != -1 {
		t.Fatalf("%q %+v", kinds(ss), ss)
	}
	tb := tbl(PathNet)
	tb.Lenient = true
	p = &Planner{Tables: map[int]*Table{1: tb}}
	ss, err = p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpDelete, Before: row("2", "x", "y")}, cce.Event{Op: cce.OpUpdate, After: row("3", "?", "z")})})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ss {
		if s.Rows != -1 {
			t.Errorf("a statement of a table being snapshotted is counted: %+v", s)
		}
	}
}

// On the row-by-row path a table being snapshotted tolerates what the net path tolerates: an update of a row that is not copied yet is an upsert, and its delete is not counted.
func TestLenientRowwisePath(t *testing.T) {
	tb := tbl(PathRowwise)
	tb.Lenient = true
	p := &Planner{Tables: map[int]*Table{1: tb}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpUpdate, Before: row("3", "a", "b"), After: row("3", "a", "z")}, cce.Event{Op: cce.OpDelete, Before: row("4", "x", "y")})})
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) == 0 {
		t.Fatal("no statements")
	}
	for _, s := range ss {
		if s.Kind == 'u' || (s.Kind != 'c' && s.Rows != -1) {
			t.Errorf("a statement of a lenient table is counted or an update: %+v", s)
		}
	}
}

// A snapshot row on the row-by-row path is an upsert as well: an unchecked delete of its key, then the insert.
func TestSnapshotRowsAreUpsertsRowwise(t *testing.T) {
	p := &Planner{Tables: map[int]*Table{1: tbl(PathRowwise)}}
	ss, err := p.Plan([]*cce.Txn{txn(cce.Event{Op: cce.OpRead, After: row("1", "a", "b")}, cce.Event{Op: cce.OpRead, After: row("2", "a", "b")})})
	if err != nil {
		t.Fatal(err)
	}
	if kinds(ss) != "dc" || ss[0].Rows != -1 {
		t.Fatalf("%q %+v", kinds(ss), ss)
	}
}
