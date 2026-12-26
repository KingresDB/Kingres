// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import (
	"os"
	"runtime"
	"testing"
	"time"
)

// the predicate edge pruning: S scans and writes reg1; I starts after S ended, reads reg1 stale (S's remote branch not yet visible) and inserts a row
func TestR2PredPrune(t *testing.T) {
	h := hist()
	t0 := time.Unix(1000, 0)
	scan := MicroOp{Table: TPred, Kind: OpScan, Lo: 0, Hi: 3}
	s := tx(h, 1, []int{0, 1}, scan, wr(1, 10, 0))
	s.Start, s.End = t0, t0.Add(time.Second)
	i := tx(h, 2, []int{0, 1}, rr(1, 0), MicroOp{Table: TPred, Kind: OpInsert, Key: 1, Val: 50})
	i.Start, i.End = t0.Add(2*time.Second), t0.Add(3*time.Second)
	h.FinalReg[1] = 10
	h.FinalPred[1] = []int64{50}
	r := report(t, "pred prune", h)
	if r.CycleCounts()[ClassG2Pred] == 0 {
		t.Errorf("the predicate cycle is hidden when the scan ended before the inserter began: %v", r.CycleCounts())
	}
}

func TestR2PredPruneControl(t *testing.T) {
	h := hist()
	t0 := time.Unix(1000, 0)
	scan := MicroOp{Table: TPred, Kind: OpScan, Lo: 0, Hi: 3}
	s := tx(h, 1, []int{0, 1}, scan, wr(1, 10, 0))
	s.Start, s.End = t0, t0.Add(3*time.Second)
	i := tx(h, 2, []int{0, 1}, rr(1, 0), MicroOp{Table: TPred, Kind: OpInsert, Key: 1, Val: 50})
	i.Start, i.End = t0.Add(2*time.Second), t0.Add(4*time.Second)
	h.FinalReg[1] = 10
	h.FinalPred[1] = []int64{50}
	r := report(t, "pred control (overlapping)", h)
	if r.Clean() {
		t.Error("control must be detected")
	}
}

// A scan that saw every earlier row and missed none must give no edge to them (the tree must not invent anti-dependencies), and a scan that missed a
// committed earlier row is a G-single-pred through a wr edge back.
func TestPredTreeNoFalseEdges(t *testing.T) {
	h := hist()
	scan := func(seen ...int64) MicroOp { return MicroOp{Table: TPred, Kind: OpScan, Lo: 0, Hi: 3, Seen: seen} }
	ins := func(k int, v int64) MicroOp { return MicroOp{Table: TPred, Kind: OpInsert, Key: k, Val: v} }
	tx(h, 1, []int{0}, ins(1, 10))
	tx(h, 2, []int{0}, ins(1, 11))
	tx(h, 3, []int{0}, ins(2, 12))
	tx(h, 4, []int{0, 1}, scan(10, 11, 12), ins(0, 13)) // sees everything, inserts its own row (unseen by itself)
	h.FinalPred[1] = []int64{10, 11}
	h.FinalPred[2] = []int64{12}
	h.FinalPred[0] = []int64{13}
	r := report(t, "tree, no anomaly", h)
	if !r.Clean() {
		t.Errorf("false cycle: %v %v", r.CycleCounts(), firstText(r))
	}
}

// The memory and time of the check at the size of the T6 target, on synthetic histories (run by hand with -run Perf -v).
func TestPerfBigHistory(t *testing.T) {
	if testing.Short() || os.Getenv("XG_PERF") == "" {
		t.Skip("set XG_PERF=1 to run")
	}
	for _, m := range []SimMode{SimOCC, SimSnapshot} {
		n := 200000
		if m == SimSnapshot {
			n = 60000
		}
		h := Simulate(SimConfig{Mode: m, Txns: n, Concurrency: 24, ListKeys: 400, RegKeys: 200, PredKeys: 200, Groups: 3, Seed: 9})
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		s := time.Now()
		r := Check(h)
		runtime.ReadMemStats(&after)
		t.Logf("mode %v: committed=%d cycles=%v findings=%d check=%v heap-in-use-after=%d MB, total-alloc=%d MB, sys=%d MB", m, r.Committed, r.CycleCounts(), len(r.Findings), time.Since(s), after.HeapInuse>>20, (after.TotalAlloc-before.TotalAlloc)>>20, after.Sys>>20)
	}
}
