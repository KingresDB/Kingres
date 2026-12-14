// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcstore_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

func TestSystemEdgesAndTableRuntimeRecords(t *testing.T) {
	r, db := newRecords(t)
	ctx := context.Background()
	s, _ := r.CreateSource(ctx, src(), who)
	m, _ := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m1", SourceID: s.ID, Database: "target"}, who)
	_ = r.AddTables(ctx, m.ID, []cdcstore.TableInput{
		{SourceSchema: "app", SourceTable: "a", TargetSchema: "app", TargetTable: "a", Kind: "local", StructureDigest: "d"},
		{SourceSchema: "app", SourceTable: "b", TargetSchema: "app", TargetTable: "b", Kind: "local", StructureDigest: "d"},
	})
	if _, err := r.SystemTransition(ctx, m.ID, cdcmirror.Streaming, "x", ""); code(err) != cdcmirror.CodeInvalidState {
		t.Fatalf("a draft mirror cannot be streaming: %v", err)
	}
	if _, err := db.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET state = 'preparing'`); err != nil {
		t.Fatal(err)
	}
	if mm, err := r.SystemTransition(ctx, m.ID, cdcmirror.Snapshotting, "prepared", ""); err != nil || mm.State != "snapshotting" || mm.StartedAt == nil {
		t.Fatalf("%+v %v", mm, err)
	}
	if _, err := r.SystemTransition(ctx, m.ID, cdcmirror.Snapshotting, "again", ""); err != nil {
		t.Fatalf("the same state is left as it is: %v", err)
	}
	if err := r.BeginTableSnapshot(ctx, m.ID, "app", "a", "incremental"); err != nil {
		t.Fatal(err)
	}
	if err := r.AddRows(ctx, m.ID, "app", "a", 10, 2); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkTableMirrored(ctx, m.ID, "app", "a", []byte(`{"kind":"postgres"}`)); err != nil {
		t.Fatal(err)
	}
	if err := r.BlockTable(ctx, m.ID, "app", "a", "truncate_seen", []byte(`{"lsn":"0/9"}`)); err != nil {
		t.Fatal(err)
	}
	if err := r.BlockTable(ctx, m.ID, "app", "a", "row_missing", []byte(`{"lsn":"0/A"}`)); err != nil {
		t.Fatal(err)
	}
	if err := r.AddSkipped(ctx, m.ID, "app", "a", 0); err != nil {
		t.Fatal(err)
	}
	ts, _ := r.ListTables(ctx, m.ID)
	if ts[0].State != "blocked" || ts[0].BlockedCode != "truncate_seen" || ts[0].RowsCopied != 10 || ts[0].RowsApplied != 2 {
		t.Fatalf("a table blocked keeps its first code: %+v", ts[0])
	}
	// a paused mirror, the approval, and its use
	if _, err := r.SystemTransition(ctx, m.ID, cdcmirror.Paused, "table_blocked", "app.a"); err != nil {
		t.Fatal(err)
	}
	if err := r.ApproveTruncate(ctx, m.ID, "app", "a"); err != nil {
		t.Fatal(err)
	}
	ap, err := r.TableApprovals(ctx, m.ID)
	if err != nil || ap["app.a"] != `{"lsn": "0/9"}` {
		t.Fatalf("%v %v", ap, err)
	}
	if err := r.ConsumeTruncateApproval(ctx, m.ID, "app", "a"); err != nil {
		t.Fatal(err)
	}
	ts, _ = r.ListTables(ctx, m.ID)
	if ts[0].State != "mirrored" || ts[0].BlockedCode != "" {
		t.Fatalf("%+v", ts[0])
	}
	if ap, _ = r.TableApprovals(ctx, m.ID); len(ap) != 0 {
		t.Fatalf("%v", ap)
	}
}

// Review rev25mir H4 (rule C8): the first structure of a table is recorded, a different one is a change, and a re-snapshot adopts the new one.
func TestRecordStructureDetectsAChangeAndAReSnapshotAdoptsIt(t *testing.T) {
	r, _ := newRecords(t)
	ctx := context.Background()
	s, _ := r.CreateSource(ctx, src(), who)
	m, _ := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m1", SourceID: s.ID, Database: "target"}, who)
	_ = r.AddTables(ctx, m.ID, []cdcstore.TableInput{{SourceSchema: "app", SourceTable: "a", TargetSchema: "app", TargetTable: "a", Kind: "local"}})
	cols := json.RawMessage(`[{"name":"id","sourceType":"int"}]`)
	if ch, _, err := r.RecordStructure(ctx, m.ID, "app", "a", "d1", cols); err != nil || ch {
		t.Fatalf("the first structure is recorded: %v %v", ch, err)
	}
	if ch, _, err := r.RecordStructure(ctx, m.ID, "app", "a", "d1", cols); err != nil || ch {
		t.Fatalf("the same structure is no change: %v %v", ch, err)
	}
	if ch, old, err := r.RecordStructure(ctx, m.ID, "app", "a", "d2", cols); err != nil || !ch || old != "d1" {
		t.Fatalf("a different structure is a change: %v %q %v", ch, old, err)
	}
	if err := r.BeginTableSnapshot(ctx, m.ID, "app", "a", "incremental"); err != nil {
		t.Fatal(err)
	}
	if ch, _, err := r.RecordStructure(ctx, m.ID, "app", "a", "d2", cols); err != nil || ch {
		t.Fatalf("a re-snapshot adopts the new structure: %v %v", ch, err)
	}
}
