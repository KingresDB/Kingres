// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

func TestMemStoreRules(t *testing.T) {
	m := NewMemStore()
	a, err := m.Create(bg, 1, Row{Name: "a", SubmissionURL: "https://a.example", VKey: "ka", CreatedBy: "x", Enabled: true})
	if err != nil || a.Revision != 1 || a.EnabledSince == nil {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err := m.Create(bg, 1, Row{Name: "a", VKey: "kb"}); !errors.Is(err, ErrExists) {
		t.Errorf("name: %v", err)
	}
	if _, err := m.Create(bg, 1, Row{Name: "b", VKey: "ka"}); !errors.Is(err, ErrExists) {
		t.Errorf("key: %v", err)
	}
	// the term guard
	if _, err := m.Create(bg, 2, Row{Name: "c", VKey: "kc"}); !errors.Is(err, scheduler.ErrDeposed) {
		t.Errorf("a write under another term: %v", err)
	}
	for kind, f := range map[string]func() error{
		"settings": func() error { return m.SetSettings(bg, 2, DefaultSettings()) },
		"cosignature": func() error {
			return m.PutCosignature(bg, 2, Cosignature{WitnessID: a.ID, LogID: 1, Size: 1, Sig: make([]byte, 64)}, State{WitnessID: a.ID, LogID: 1}, 1)
		},
		"state":  func() error { return m.PutState(bg, 2, State{WitnessID: a.ID, LogID: 1}, 1) },
		"delete": func() error { return m.Delete(bg, 2, a.ID) },
		"update": func() error { _, err := m.Update(bg, 2, a, 1); return err },
	} {
		if err := f(); !errors.Is(err, scheduler.ErrDeposed) {
			t.Errorf("%s under another term: %v", kind, err)
		}
	}
	// a result for an old revision is dropped
	cs := Cosignature{WitnessID: a.ID, LogID: 1, Size: 5, Name: "n", Time: 100, Sig: make([]byte, 64)}
	if err := m.PutCosignature(bg, 1, cs, State{WitnessID: a.ID, LogID: 1, CosignedSize: 5}, 7); !errors.Is(err, ErrConflict) {
		t.Errorf("a stale revision: %v", err)
	}
	if err := m.PutCosignature(bg, 1, cs, State{WitnessID: a.ID, LogID: 1, CosignedSize: 5}, 1); err != nil {
		t.Fatal(err)
	}
	// an older time does not replace a newer one, a newer does
	older := cs
	older.Time = 50
	_ = m.PutCosignature(bg, 1, older, State{WitnessID: a.ID, LogID: 1, CosignedSize: 5}, 1)
	got, _ := m.Cosignatures(bg, 1, 5)
	if len(got) != 1 || got[0].Time != 100 {
		t.Fatalf("%+v", got)
	}
	newer := cs
	newer.Time = 200
	_ = m.PutCosignature(bg, 1, newer, State{WitnessID: a.ID, LogID: 1, CosignedSize: 5}, 1)
	got, _ = m.Cosignatures(bg, 1, 5)
	if len(got) != 1 || got[0].Time != 200 {
		t.Fatalf("%+v", got)
	}
	// the delete cascades
	if err := m.Delete(bg, 1, a.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Cosignatures(bg, 1, 5); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	if sts, _ := m.States(bg); len(sts) != 0 {
		t.Fatalf("%+v", sts)
	}
	if err := m.PutState(bg, 1, State{WitnessID: a.ID, LogID: 1}, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("a result for a deleted witness: %v", err)
	}
}
