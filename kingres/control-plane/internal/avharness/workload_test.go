// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"context"
	"testing"
	"time"
)

// runMem runs the workload against a fake store and checks the history, with the final read.
func runMem(t *testing.T, m *MemStore, cfg Config, opt Options) (*Report, Summary) {
	t.Helper()
	rec := NewRecorder(nil)
	if cfg.Run == 0 {
		cfg.Run = 700 * time.Millisecond
	}
	sum, err := Run(context.Background(), m, MemLayout(m.Groups, 200000), rec, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := Final(context.Background(), m, rec, 1000, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	return Check(rec.Events(), opt), sum
}

var memCfg = Config{Writers: 4, Readers: 4, MinParts: 2, MaxParts: 3, RowsPerPart: 2, RetireEvery: 4, RetireAge: 20, ReadWindow: 100, Seed: 1}

// The first negative control of the harness itself: a store whose commit becomes visible group by group (today's
// behaviour) must be reported, with a rate, for every statement shape.
func TestFracturedStoreIsReported(t *testing.T) {
	for _, shape := range []string{ShapeWindow, ShapeScan, ShapeOrdered, ShapeKeys} {
		t.Run(shape, func(t *testing.T) {
			m := NewMemStore(3, 11)
			m.Gap = 150 * time.Microsecond
			cfg := memCfg
			cfg.ReadShapes = []string{shape}
			rep, sum := runMem(t, m, cfg, Options{})
			t.Logf("%s: %+v, fractured reads %d of %d (rate %.3f), txs %d", shape, sum, rep.Stats.ReadsWithFracture, rep.Stats.ReadsOK, rep.Stats.FractureRate, rep.Stats.FracturedTxs)
			if rep.Count(KFractured) == 0 || rep.Valid() {
				t.Fatalf("no fracture found in a store that makes commits visible group by group:\n%s", rep)
			}
			if rep.Stats.WritesOK == 0 || rep.Stats.ReadsOK == 0 || rep.Stats.RetiresOK == 0 {
				t.Errorf("the workload did not do its work: %+v", rep.Stats)
			}
		})
	}
}

// The positive control: with atomic visibility the same workload must find nothing, and must still be a real workload.
func TestAtomicStoreHasNoFinding(t *testing.T) {
	m := NewMemStore(3, 12)
	m.Gap = 150 * time.Microsecond
	m.Atomic = true
	m.FailRate = 0.1 // rolled back transactions change nothing
	rep, sum := runMem(t, m, memCfg, Options{})
	t.Logf("%+v\n%s", sum, rep)
	if !rep.Valid() {
		t.Fatalf("an atomic store produced findings:\n%s", rep)
	}
	if rep.Stats.WritesOK < 50 || rep.Stats.ReadsOK < 50 || rep.Stats.WritesFail == 0 || rep.Stats.RetiresOK == 0 || rep.Stats.MultiGroupWritesOK == 0 || rep.Stats.FinalReads != 1 {
		t.Errorf("the workload did too little to prove anything: %+v", rep.Stats)
	}
}

// Every other bug of the fake store has its own detector.
func TestEachBugOfTheStoreIsFound(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(m *MemStore)
		kind string
	}{
		{"lost write", func(m *MemStore) { m.LoseEvery = 5 }, KLost},
		{"aborted read", func(m *MemStore) { m.FailRate, m.AbortApplies = 0.3, true }, KAborted},
		{"duplicate row", func(m *MemStore) { m.DuplicateRow = true }, KDuplicate},
		{"lost part of an indeterminate write", func(m *MemStore) { m.InfoRate = 0.3 }, KPartialFinal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewMemStore(3, 13)
			m.Atomic = true
			tc.set(m)
			cfg := memCfg
			cfg.RetireEvery = 0
			rep, _ := runMem(t, m, cfg, Options{})
			if rep.Count(tc.kind) == 0 || rep.Valid() {
				t.Fatalf("%s not found:\n%s", tc.kind, rep)
			}
		})
	}
}

func TestWorkloadSpreadsTransactionsOverGroups(t *testing.T) {
	m := NewMemStore(4, 14)
	m.Atomic = true
	rec := NewRecorder(nil)
	cfg := memCfg
	cfg.MinParts, cfg.MaxParts, cfg.Run = 3, 4, 300*time.Millisecond
	if _, err := Run(context.Background(), m, MemLayout(4, 100000), rec, cfg); err != nil {
		t.Fatal(err)
	}
	groups := map[int]int{}
	for _, e := range rec.Events() {
		if e.F == FWrite && e.Type == Invoke {
			set := map[int]bool{}
			for _, r := range e.Rows {
				set[r.G] = true
			}
			if len(set) < 3 || len(e.Rows) != len(set)*2 {
				t.Fatalf("transaction %d: %d groups, %d rows", e.Tx, len(set), len(e.Rows))
			}
			groups[len(set)]++
		}
	}
	if groups[3] == 0 || groups[4] == 0 {
		t.Errorf("the spread of groups per transaction: %v", groups)
	}
}

func TestRunNeedsTwoGroups(t *testing.T) {
	m := NewMemStore(1, 15)
	if _, err := Run(context.Background(), m, MemLayout(1, 1000), NewRecorder(nil), Config{Run: time.Millisecond}); err == nil {
		t.Error("a single group cannot make distributed transactions")
	}
}
