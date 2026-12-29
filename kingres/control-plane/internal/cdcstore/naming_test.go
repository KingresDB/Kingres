// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcstore_test

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnaming"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// ADR 0086: the names of a mirror at its source are chosen when it is made and stored with it; a mirror is refused, retryably, while the cluster id is unknown; an old mirror keeps
// the old names; a new mirror keeps its names after the cluster id changes.
func TestMirrorNamesAreChosenAtCreationAndStored(t *testing.T) {
	r, _ := newRecords(t)
	ctx := context.Background()
	t.Cleanup(func() { cdcnaming.SetNaming(nil) })
	s, err := r.CreateSource(ctx, src(), who)
	if err != nil {
		t.Fatal(err)
	}
	// a mirror made while no cluster id source is set (as before 0.6.0): old names
	old, err := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "old", SourceID: s.ID, Database: "t"}, who)
	if err != nil || old.NameTag != "" {
		t.Fatalf("old: %+v %v", old, err)
	}
	cid := ""
	cdcnaming.SetNaming(func() string { return cid })
	_, err = r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "refused", SourceID: s.ID, Database: "t"}, who)
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.ServiceUnavailable {
		t.Fatalf("an unknown cluster id must refuse the creation, retryably: %v", err)
	}
	if ms, _ := r.ListMirrors(ctx); len(ms) != 1 {
		t.Fatalf("the refused mirror left a row: %d", len(ms))
	}
	cid = "3f2a9c10-7b11-4c5e-9d02-6a1b2c3d4e5f"
	nm, err := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "new", SourceID: s.ID, Database: "t"}, who)
	if err != nil || nm.NameTag != "3f2a9c10" || nm.ReplicaID == 0 {
		t.Fatalf("new: %+v %v", nm, err)
	}
	// the cluster id changes; the mirrors are read again from the store
	cid = "b81d00aa-0f6e-47a7-8c3a-111122223333"
	cdcnaming.Remember(old.ID, "x", 1) // anything: the next read of the row restores the stored fact
	if _, err := r.ListMirrors(ctx); err != nil {
		t.Fatal(err)
	}
	if cdcnaming.SlotName(old.ID) != "kingres_cdc_"+itoa(old.ID) {
		t.Fatalf("the old mirror changed its name: %s", cdcnaming.SlotName(old.ID))
	}
	if cdcnaming.SlotName(nm.ID) != "kingres_cdc_3f2a9c10_"+itoa(nm.ID) || cdcnaming.ReplicaID(nm.ID) != nm.ReplicaID {
		t.Fatalf("the new mirror followed the cluster id: %s", cdcnaming.SlotName(nm.ID))
	}
}

func itoa(i int64) string {
	s := ""
	for ; i > 0; i /= 10 {
		s = string(rune('0'+i%10)) + s
	}
	return s
}

// ADR 0086, trial K-T3: a snapshot that starts again from the first row begins its count at zero (3 rows showed as 21 after restarted attempts); a mirrored table keeps its count.
func TestResetRowsCopiedOfARestartedSnapshot(t *testing.T) {
	r, db := newRecords(t)
	ctx := context.Background()
	s, err := r.CreateSource(ctx, src(), who)
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m1", SourceID: s.ID, Database: "t"}, who)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.AddTables(ctx, m.ID, []cdcstore.TableInput{
		{SourceSchema: "app", SourceTable: "a", TargetSchema: "app", TargetTable: "a", Kind: "local", StructureDigest: "d"},
		{SourceSchema: "app", SourceTable: "b", TargetSchema: "app", TargetTable: "b", Kind: "local", StructureDigest: "d"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET state = 'snapshotting' WHERE source_table = 'a'; UPDATE kingres_cp.cdc_mirror_table SET state = 'mirrored' WHERE source_table = 'b'`); err != nil {
		t.Fatal(err)
	}
	for _, tb := range []string{"a", "b"} {
		for i := 0; i < 7; i++ { // seven attempts count 3 rows each
			if err := r.AddRows(ctx, m.ID, "app", tb, 3, 0); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.ResetRowsCopied(ctx, m.ID, "app", tb); err != nil {
			t.Fatal(err)
		}
		if err := r.AddRows(ctx, m.ID, "app", tb, 3, 0); err != nil {
			t.Fatal(err)
		}
	}
	ts, err := r.ListTables(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range ts {
		want := int64(3)
		if tr.SourceTable == "b" {
			want = 24 // a mirrored table is not reset
		}
		if tr.RowsCopied != want {
			t.Errorf("%s: rowsCopied %d, want %d", tr.SourceTable, tr.RowsCopied, want)
		}
	}
}
