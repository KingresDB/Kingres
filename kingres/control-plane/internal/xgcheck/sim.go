// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import (
	"math/rand"
	"time"
)

// SimMode is the concurrency control of the in-memory engine that makes known histories for the self-test of the checker.
type SimMode int

const (
	// SimSerial runs the transactions one after the other: every history is serializable, the checker must report nothing.
	SimSerial SimMode = iota
	// SimSnapshot is snapshot isolation with first-committer-wins and nothing else: write skew and the long fork happen, the checker must report them.
	SimSnapshot
	// SimOCC is snapshot isolation plus the validation that no key (or range) read was changed by a transaction that committed after the snapshot:
	// serializable, the checker must report nothing although the transactions overlap.
	SimOCC
)

// SimConfig describes a simulated run.
type SimConfig struct {
	Mode        SimMode
	Txns        int
	Concurrency int // how many transactions are open at once
	ListKeys    int
	RegKeys     int
	PredKeys    int
	Groups      int
	Seed        int64
}

type simTxn struct {
	t       *Txn
	snap    int // commit counter at the snapshot
	plan    []planOp
	next    int
	lists   map[int][]int64 // the keys it changed, with the new list
	regs    map[int]int64
	rows    []MicroOp
	readsL  map[int]bool
	readsR  map[int]bool
	scans   [][2]int
	aborted bool
}

type planOp struct {
	table Table
	kind  OpKind
	key   int
	lo    int
	hi    int
}

type version struct {
	at    int // commit counter value
	list  []int64
	value int64
}

// Simulate runs the engine and returns the history with its final state.
func Simulate(cfg SimConfig) *History {
	rng := rand.New(rand.NewSource(cfg.Seed))
	h := &History{FinalList: map[int][]int64{}, FinalReg: map[int]int64{}, FinalPred: map[int][]int64{}}
	h.GroupOf = func(tb Table, k int) int { return k % maxInt(cfg.Groups, 1) }
	lists := map[int][]version{}
	regs := map[int][]version{}
	type row struct {
		k  int
		v  int64
		at int
	}
	var rows []row
	commitCtr := 0
	lastList := map[int]int{} // key -> counter of the last commit that changed it
	lastReg := map[int]int{}
	lastRow := map[int]int{} // pred key -> counter of the last insert
	nextVal := int64(1)
	open := []*simTxn{}
	started := 0

	snapList := func(key, snap int) []int64 {
		var out []int64
		for _, v := range lists[key] {
			if v.at <= snap {
				out = v.list
			}
		}
		return append([]int64(nil), out...)
	}
	snapReg := func(key, snap int) int64 {
		var out int64
		for _, v := range regs[key] {
			if v.at <= snap {
				out = v.value
			}
		}
		return out
	}
	newTxn := func() *simTxn {
		started++
		st := &simTxn{t: &Txn{ID: started, Process: started % maxInt(cfg.Concurrency, 1), Origin: started % maxInt(cfg.Groups, 1), Start: time.Unix(int64(started), 0)},
			snap: commitCtr, lists: map[int][]int64{}, regs: map[int]int64{}, readsL: map[int]bool{}, readsR: map[int]bool{}}
		n := 1 + rng.Intn(4)
		for i := 0; i < n; i++ {
			switch rng.Intn(5) {
			case 0, 1:
				kind := OpRead
				if rng.Intn(2) == 0 {
					kind = OpAppend
				}
				st.plan = append(st.plan, planOp{table: TList, kind: kind, key: rng.Intn(maxInt(cfg.ListKeys, 1))})
			case 2:
				kind := OpRead
				if rng.Intn(2) == 0 {
					kind = OpWrite
				}
				if cfg.RegKeys > 0 {
					st.plan = append(st.plan, planOp{table: TReg, kind: kind, key: rng.Intn(cfg.RegKeys)})
				}
			default:
				if cfg.PredKeys > 0 {
					if rng.Intn(2) == 0 {
						st.plan = append(st.plan, planOp{table: TPred, kind: OpInsert, key: rng.Intn(cfg.PredKeys)})
					} else {
						lo := rng.Intn(cfg.PredKeys)
						st.plan = append(st.plan, planOp{table: TPred, kind: OpScan, lo: lo, hi: minInt(lo+1+rng.Intn(3), cfg.PredKeys-1)})
					}
				}
			}
		}
		groups := map[int]bool{}
		for _, p := range st.plan {
			k := p.key
			if p.kind == OpScan {
				for g := p.lo; g <= p.hi; g++ {
					groups[h.GroupOf(p.table, g)] = true
				}
				continue
			}
			groups[h.GroupOf(p.table, k)] = true
		}
		for g := range groups {
			st.t.Groups = append(st.t.Groups, g)
		}
		return st
	}
	step := func(st *simTxn) {
		p := st.plan[st.next]
		st.next++
		t := st.t
		switch {
		case p.table == TList && p.kind == OpRead:
			l, changed := st.lists[p.key]
			if !changed {
				l = snapList(p.key, st.snap)
				st.readsL[p.key] = true
			}
			t.Ops = append(t.Ops, MicroOp{Table: TList, Kind: OpRead, Key: p.key, Seen: append([]int64(nil), l...)})
		case p.table == TList && p.kind == OpAppend:
			l, changed := st.lists[p.key]
			if !changed {
				l = snapList(p.key, st.snap)
				st.readsL[p.key] = true // an append reads the list it extends
			}
			v := nextVal
			nextVal++
			st.lists[p.key] = append(append([]int64(nil), l...), v)
			t.Ops = append(t.Ops, MicroOp{Table: TList, Kind: OpAppend, Key: p.key, Val: v})
		case p.table == TReg && p.kind == OpRead:
			v, own := st.regs[p.key]
			if !own {
				v = snapReg(p.key, st.snap)
				st.readsR[p.key] = true
			}
			t.Ops = append(t.Ops, MicroOp{Table: TReg, Kind: OpRead, Key: p.key, Val: v})
		case p.table == TReg && p.kind == OpWrite:
			prev, own := st.regs[p.key]
			if !own {
				prev = snapReg(p.key, st.snap)
				st.readsR[p.key] = true
			}
			v := nextVal
			nextVal++
			st.regs[p.key] = v
			t.Ops = append(t.Ops, MicroOp{Table: TReg, Kind: OpWrite, Key: p.key, Val: v, Prev: prev})
		case p.table == TPred && p.kind == OpInsert:
			v := nextVal
			nextVal++
			o := MicroOp{Table: TPred, Kind: OpInsert, Key: p.key, Val: v}
			st.rows = append(st.rows, o)
			t.Ops = append(t.Ops, o)
		case p.table == TPred && p.kind == OpScan:
			var seen []int64
			for _, r := range rows {
				if r.k >= p.lo && r.k <= p.hi && r.at <= st.snap {
					seen = append(seen, r.v)
				}
			}
			for _, o := range st.rows { // own rows
				if o.Key >= p.lo && o.Key <= p.hi {
					seen = append(seen, o.Val)
				}
			}
			st.scans = append(st.scans, [2]int{p.lo, p.hi})
			t.Ops = append(t.Ops, MicroOp{Table: TPred, Kind: OpScan, Lo: p.lo, Hi: p.hi, Seen: seen})
		}
	}
	commit := func(st *simTxn) bool {
		// first committer wins on the keys it wrote
		for k := range st.lists {
			if lastList[k] > st.snap {
				return false
			}
		}
		for k := range st.regs {
			if lastReg[k] > st.snap {
				return false
			}
		}
		if cfg.Mode == SimOCC {
			for k := range st.readsL {
				if lastList[k] > st.snap {
					return false
				}
			}
			for k := range st.readsR {
				if lastReg[k] > st.snap {
					return false
				}
			}
			for _, s := range st.scans {
				for k := s[0]; k <= s[1]; k++ {
					if lastRow[k] > st.snap {
						return false
					}
				}
			}
		}
		commitCtr++
		for k, l := range st.lists {
			lists[k] = append(lists[k], version{at: commitCtr, list: l})
			lastList[k] = commitCtr
		}
		for k, v := range st.regs {
			regs[k] = append(regs[k], version{at: commitCtr, value: v})
			lastReg[k] = commitCtr
		}
		for _, o := range st.rows {
			rows = append(rows, row{k: o.Key, v: o.Val, at: commitCtr})
			lastRow[o.Key] = commitCtr
		}
		return true
	}
	finish := func(st *simTxn) {
		ok := commit(st)
		st.t.End = time.Unix(int64(started)+1, 0)
		if ok {
			st.t.Status = Committed
		} else {
			st.t.Status = Aborted
			st.t.Err = "40001 simulated"
		}
		h.Txns = append(h.Txns, st.t)
	}

	conc := cfg.Concurrency
	if cfg.Mode == SimSerial || conc < 1 {
		conc = 1
	}
	for started < cfg.Txns || len(open) > 0 {
		for len(open) < conc && started < cfg.Txns {
			open = append(open, newTxn())
		}
		i := rng.Intn(len(open))
		st := open[i]
		if st.next < len(st.plan) {
			step(st)
			continue
		}
		finish(st)
		open = append(open[:i], open[i+1:]...)
	}
	// the final state
	for k := range lists {
		h.FinalList[k] = snapList(k, commitCtr)
	}
	for k := 0; k < cfg.ListKeys; k++ {
		if _, ok := h.FinalList[k]; !ok {
			h.FinalList[k] = nil
		}
	}
	for k := range regs {
		h.FinalReg[k] = snapReg(k, commitCtr)
	}
	for _, r := range rows {
		h.FinalPred[r.k] = append(h.FinalPred[r.k], r.v)
	}
	return h
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
