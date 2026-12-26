// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import (
	"fmt"
	"strings"
)

// SelfTestCase is one check of the checker itself.
type SelfTestCase struct {
	Name string
	Err  error
}

// SelfTest runs the checks of the checker (test plan T3: "the checker also verifies its own inference against an in-memory serial replay of a known
// serial schedule", and the histories it must fail on). It needs no cluster.
func SelfTest() []SelfTestCase {
	var out []SelfTestCase
	add := func(name string, err error) { out = append(out, SelfTestCase{Name: name, Err: err}) }

	// 1. serial and validated engines: no finding, many seeds
	for _, mode := range []struct {
		name string
		m    SimMode
		conc int
	}{{"serial replay", SimSerial, 1}, {"snapshot isolation with read validation (serializable)", SimOCC, 8}} {
		var err error
		for seed := int64(1); seed <= 30 && err == nil; seed++ {
			h := Simulate(SimConfig{Mode: mode.m, Txns: 400, Concurrency: mode.conc, ListKeys: 6, RegKeys: 4, PredKeys: 6, Groups: 3, Seed: seed})
			if r := Check(h); !r.Clean() {
				err = fmt.Errorf("seed %d: the checker reports an anomaly on a serializable history:\n%s%s", seed, r.Summary(), firstText(r))
			} else if r.Committed < 20 {
				err = fmt.Errorf("seed %d: only %d transactions committed, the run proves nothing", seed, r.Committed)
			}
		}
		add("no false positive: "+mode.name+" (30 seeds)", err)
	}

	// 2. plain snapshot isolation: the checker must find write skew and must not find G0 or G1
	{
		classes := map[Class]int{}
		var err error
		for seed := int64(1); seed <= 30; seed++ {
			h := Simulate(SimConfig{Mode: SimSnapshot, Txns: 400, Concurrency: 8, ListKeys: 6, RegKeys: 4, PredKeys: 6, Groups: 3, Seed: seed})
			r := Check(h)
			for c, n := range r.CycleCounts() {
				classes[c] += n
			}
			for _, f := range r.Findings {
				if err == nil {
					err = fmt.Errorf("seed %d: a finding on snapshot isolation that is not a cycle: %s", seed, f)
				}
			}
		}
		if err == nil && classes[ClassG0]+classes[ClassG1c] != 0 {
			err = fmt.Errorf("G0 or G1c reported on snapshot isolation, which cannot have them: %v", classes)
		}
		if err == nil && classes[ClassG2Item]+classes[ClassGSingle]+classes[ClassG2Pred]+classes[ClassSkewPred] == 0 {
			err = fmt.Errorf("no G2 or G-single cycle found in 30 seeds of plain snapshot isolation: %v", classes)
		}
		add(fmt.Sprintf("sensitivity: snapshot isolation shows write skew (%v)", classes), err)
	}

	// 3. hand-made histories
	for _, hc := range handmade() {
		r := Check(hc.h)
		var err error
		switch {
		case hc.wantClass != "":
			if r.CycleCounts()[hc.wantClass] == 0 {
				err = fmt.Errorf("expected a %s cycle, got:\n%s%s", hc.wantClass, r.Summary(), firstText(r))
			}
		case hc.wantFinding != "":
			found := false
			for _, f := range r.Findings {
				if f.Class == hc.wantFinding {
					found = true
				}
			}
			if !found {
				err = fmt.Errorf("expected a %q finding, got: %v / %s", hc.wantFinding, r.Findings, r.Summary())
			}
		default:
			if !r.Clean() {
				err = fmt.Errorf("expected nothing, got:\n%s%s", r.Summary(), firstText(r))
			}
		}
		add("history: "+hc.name, err)
	}
	return out
}

func firstText(r *Result) string {
	if len(r.CycleText) > 0 {
		return r.CycleText[0] + "\n"
	}
	if len(r.Findings) > 0 {
		return r.Findings[0].String() + "\n"
	}
	return ""
}

type handCase struct {
	name        string
	h           *History
	wantClass   Class
	wantFinding string
}

func hist() *History {
	return &History{FinalList: map[int][]int64{}, FinalReg: map[int]int64{}, FinalPred: map[int][]int64{}, GroupOf: func(Table, int) int { return 0 }}
}

func tx(h *History, id int, groups []int, ops ...MicroOp) *Txn {
	t := &Txn{ID: id, Groups: groups, Status: Committed, Ops: ops}
	h.Txns = append(h.Txns, t)
	return t
}

func app(k int, v int64) MicroOp   { return MicroOp{Table: TList, Kind: OpAppend, Key: k, Val: v} }
func rd(k int, s ...int64) MicroOp { return MicroOp{Table: TList, Kind: OpRead, Key: k, Seen: s} }

func handmade() []handCase {
	var cs []handCase
	{ // issue 54 in lists: A reads x (empty) and appends to y; B reads y (empty) and appends to x
		h := hist()
		tx(h, 1, []int{0, 1}, rd(1), app(2, 10))
		tx(h, 2, []int{0, 1}, rd(2), app(1, 20))
		h.FinalList[1] = []int64{20}
		h.FinalList[2] = []int64{10}
		cs = append(cs, handCase{name: "write skew across two groups (the shape of issue 54)", h: h, wantClass: ClassG2Item})
	}
	{ // trap 1: a fractured read: Q reads x old, P appends x and y, Q reads y new
		h := hist()
		tx(h, 1, []int{0, 1}, rd(1), rd(2, 11))
		tx(h, 2, []int{0, 1}, app(1, 10), app(2, 11))
		h.FinalList[1] = []int64{10}
		h.FinalList[2] = []int64{11}
		cs = append(cs, handCase{name: "fractured read (trap 1 of the design)", h: h, wantClass: ClassGSingle})
	}
	{ // long fork: two readers see two independent writes in opposite orders
		h := hist()
		tx(h, 1, []int{0}, app(1, 10))
		tx(h, 2, []int{1}, app(2, 20))
		tx(h, 3, []int{0, 1}, rd(1, 10), rd(2))
		tx(h, 4, []int{0, 1}, rd(1), rd(2, 20))
		h.FinalList[1] = []int64{10}
		h.FinalList[2] = []int64{20}
		cs = append(cs, handCase{name: "long fork", h: h, wantClass: ClassG2Item})
	}
	{ // serial: nothing
		h := hist()
		tx(h, 1, []int{0, 1}, rd(1), app(2, 10))
		tx(h, 2, []int{0, 1}, rd(2, 10), app(1, 20))
		h.FinalList[1] = []int64{20}
		h.FinalList[2] = []int64{10}
		cs = append(cs, handCase{name: "serial order (no finding)", h: h})
	}
	{ // G1a: a read of an aborted append
		h := hist()
		t1 := tx(h, 1, []int{0}, app(1, 10))
		t1.Status = Aborted
		tx(h, 2, []int{0}, rd(1, 10))
		h.FinalList[1] = []int64{10}
		cs = append(cs, handCase{name: "read of an aborted transaction's element", h: h, wantFinding: "G1a"})
	}
	{ // G1b: a read inside another transaction's appends
		h := hist()
		tx(h, 1, []int{0}, app(1, 10), app(1, 11))
		tx(h, 2, []int{0}, rd(1, 10))
		h.FinalList[1] = []int64{10, 11}
		cs = append(cs, handCase{name: "intermediate read", h: h, wantFinding: "G1b"})
	}
	{ // two reads that disagree about the order
		h := hist()
		tx(h, 1, []int{0}, app(1, 10))
		tx(h, 2, []int{0}, app(1, 11))
		tx(h, 3, []int{0}, rd(1, 11, 10))
		h.FinalList[1] = []int64{10, 11}
		cs = append(cs, handCase{name: "read that is not a prefix of the final list", h: h, wantFinding: "incompatible-order"})
	}
	{ // a lost write: committed append missing
		h := hist()
		tx(h, 1, []int{0}, app(1, 10))
		h.FinalList[1] = nil
		cs = append(cs, handCase{name: "a committed append that is not in the final list", h: h, wantFinding: "lost-write"})
	}
	{ // phantom: the predicate skew of issue 54
		h := hist()
		scan := func(vals ...int64) MicroOp { return MicroOp{Table: TPred, Kind: OpScan, Lo: 0, Hi: 3, Seen: vals} }
		ins := func(k int, v int64) MicroOp { return MicroOp{Table: TPred, Kind: OpInsert, Key: k, Val: v} }
		tx(h, 1, []int{0, 1}, scan(), ins(1, 10))
		tx(h, 2, []int{0, 1}, scan(), ins(2, 20))
		h.FinalPred[1] = []int64{10}
		h.FinalPred[2] = []int64{20}
		cs = append(cs, handCase{name: "phantom write skew over a range that spans groups", h: h, wantClass: ClassG2Pred})
	}
	{ // a register lost update: two writes replaced the same value
		h := hist()
		w := func(k int, v, p int64) MicroOp { return MicroOp{Table: TReg, Kind: OpWrite, Key: k, Val: v, Prev: p} }
		tx(h, 1, []int{0}, w(1, 10, 0))
		tx(h, 2, []int{0}, w(1, 11, 0))
		h.FinalReg[1] = 11
		cs = append(cs, handCase{name: "register lost update", h: h, wantFinding: "lost-update"})
	}
	{ // an indeterminate transaction that applied half
		h := hist()
		t := tx(h, 1, []int{0, 1}, app(1, 10), app(2, 11))
		t.Status = Indeterminate
		h.FinalList[1] = []int64{10}
		h.FinalList[2] = nil
		cs = append(cs, handCase{name: "an indeterminate transaction that applied half of its writes", h: h, wantFinding: "atomicity"})
	}
	for i := range cs {
		cs[i].name = strings.TrimSpace(cs[i].name)
	}
	return cs
}
