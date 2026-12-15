// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// fakeSlotSession answers the read of the slot from a list (one answer for each read) and records what is run.
type fakeSlotSession struct {
	reads   []string // "none", "idle" or "active", one for each read of the slot
	next    int
	statmts []string
}

type slotRow struct{ state string }

func (r slotRow) Scan(dest ...any) error {
	if r.state == "none" {
		return pgx.ErrNoRows
	}
	*(dest[0].(*bool)) = r.state == "active"
	*(dest[1].(*string)) = "reserved"
	for _, i := range []int{2, 3, 4} {
		*(dest[i].(*string)) = "0/10"
	}
	*(dest[5].(*bool)) = false
	return nil
}

func (f *fakeSlotSession) QueryRow(context.Context, string, ...any) pgx.Row {
	s := f.reads[f.next]
	f.next++
	return slotRow{s}
}

func (f *fakeSlotSession) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	f.statmts = append(f.statmts, sql)
	return pgconn.CommandTag{}, nil
}

// Review of 0.5.1 (finding 4): the publications of a mirror are dropped only after its slot is gone. A slot that a connected runner uses keeps them.
func TestThePublicationsStayWhileTheSlotIsInUse(t *testing.T) {
	// in use when read first: nothing is run at all
	f := &fakeSlotSession{reads: []string{"active"}}
	if err := dropSlotThenPublications(context.Background(), f, 4, "in use"); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("a slot in use must be refused: %v", err)
	}
	if len(f.statmts) != 0 {
		t.Fatalf("statements ran against a slot in use: %v", f.statmts)
	}
	// a runner that connected between the first read and the drop: the slot is still there, the publications are not touched
	f = &fakeSlotSession{reads: []string{"idle", "active"}}
	if err := dropSlotThenPublications(context.Background(), f, 4, "in use"); err == nil {
		t.Fatal("a slot that is still there after the drop must be refused")
	}
	for _, s := range f.statmts {
		if strings.Contains(s, "PUBLICATION") {
			t.Fatalf("a publication was dropped while the slot exists: %v", f.statmts)
		}
	}
	// a free slot: the slot first, then both publications
	f = &fakeSlotSession{reads: []string{"idle", "none"}}
	if err := dropSlotThenPublications(context.Background(), f, 4, "in use"); err != nil {
		t.Fatal(err)
	}
	if len(f.statmts) != 3 || !strings.Contains(f.statmts[0], "pg_drop_replication_slot") || !strings.Contains(f.statmts[1], "DROP PUBLICATION") || !strings.Contains(f.statmts[2], "_ins") {
		t.Fatalf("the order is the slot, then the publications: %v", f.statmts)
	}
	// nothing at the source: the publications of a failed preparation still go
	f = &fakeSlotSession{reads: []string{"none", "none"}}
	if err := dropSlotThenPublications(context.Background(), f, 4, "in use"); err != nil || len(f.statmts) != 3 {
		t.Fatalf("%v %v", err, f.statmts)
	}
}
