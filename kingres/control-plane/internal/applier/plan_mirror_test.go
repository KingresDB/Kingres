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
