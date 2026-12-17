// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcstore_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// The record of the driver of a mirror (design section 12): the first digest is written without a journal entry, a replaced digest is journaled with the digest that was really
// replaced, the write is a compare-and-set (a request that read an old record writes nothing), and an acknowledgement is found for the kind it was made for only.
func TestDriverRecordIsACompareAndSet(t *testing.T) {
	r, db := newRecords(t)
	ctx := context.Background()
	s, err := r.CreateSource(ctx, src(), who)
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m1", SourceID: s.ID, Database: "target"}, who)
	if err != nil {
		t.Fatal(err)
	}
	events := func() []map[string]string {
		rows, err := db.Query(ctx, `SELECT detail FROM kingres_cp.cdc_mirror_event WHERE mirror_id = $1 AND code = 'driver_changed' ORDER BY event_id`, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []map[string]string
		for rows.Next() {
			var d []byte
			if err := rows.Scan(&d); err != nil {
				t.Fatal(err)
			}
			var v map[string]string
			if err := json.Unmarshal(d, &v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		return out
	}
	if d, acked, err := r.DriverRecord(ctx, m.ID, "mysql"); err != nil || d != "" || len(acked) != 0 {
		t.Fatalf("a new mirror: %q %v %v", d, acked, err)
	}
	if _, _, err := r.DriverRecord(ctx, 999, "mysql"); code(err) != cdcstore.CodeNotFound {
		t.Errorf("an unknown mirror: %v", err)
	}
	// the first record: no journal entry
	if ok, err := r.RecordDriver(ctx, m.ID, "mysql", "", "d1"); err != nil || !ok {
		t.Fatalf("the first record: %v %v", ok, err)
	}
	if d, _, _ := r.DriverRecord(ctx, m.ID, "mysql"); d != "d1" {
		t.Fatalf("recorded %q", d)
	}
	if len(events()) != 0 {
		t.Errorf("the first record is journaled: %v", events())
	}
	// the same digest again is no change
	if ok, err := r.RecordDriver(ctx, m.ID, "mysql", "d1", "d1"); err != nil || !ok || len(events()) != 0 {
		t.Errorf("the same digest: %v %v %v", ok, err, events())
	}
	// a request that read "nothing recorded" before another wrote d1 writes nothing and journals nothing
	if ok, err := r.RecordDriver(ctx, m.ID, "mysql", "", "d2"); err != nil || ok {
		t.Fatalf("a stale expectation: %v %v", ok, err)
	}
	if d, _, _ := r.DriverRecord(ctx, m.ID, "mysql"); d != "d1" || len(events()) != 0 {
		t.Errorf("the stale write changed the record: %q %v", d, events())
	}
	// an acknowledgement is per kind and digest, and the replaced digest is journaled as "from"
	if err := r.ConfirmDriver(ctx, m.ID, "mysql", "d2", "root"); err != nil {
		t.Fatal(err)
	}
	if _, acked, _ := r.DriverRecord(ctx, m.ID, "mysql"); !acked["d2"] || acked["d1"] {
		t.Errorf("acknowledged: %v", acked)
	}
	if _, acked, _ := r.DriverRecord(ctx, m.ID, "oracle"); len(acked) != 0 {
		t.Errorf("an acknowledgement of mysql shows for oracle: %v", acked)
	}
	if ok, err := r.RecordDriver(ctx, m.ID, "mysql", "d1", "d2"); err != nil || !ok {
		t.Fatalf("the change: %v %v", ok, err)
	}
	ev := events()
	if len(ev) != 1 || ev[0]["from"] != "d1" || ev[0]["to"] != "d2" || ev[0]["kind"] != "mysql" {
		t.Errorf("the journal: %v", ev)
	}
	if ok, _ := r.RecordDriver(ctx, m.ID, "mysql", "d1", "d3"); ok {
		t.Error("a write that expects the replaced digest went through")
	}
	if ev := events(); len(ev) != 1 {
		t.Errorf("a refused write is journaled: %v", ev)
	}
}
