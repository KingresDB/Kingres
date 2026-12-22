// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgmodel

import (
	"fmt"
	"hash/maphash"
	"strings"
)

// successors lists the enabled steps of a state with the states they lead to. An abort of a transaction is a successor too (a failure is always a
// possible outcome of a step that can fail).
func (w *world) successors(s *state, yield func(Step, *state, result)) {
	var tmp state
	try := func(st Step, f func(ns *state) result) {
		tmp = *s
		r := f(&tmp)
		switch r {
		case rBlocked:
			// not enabled; the timeout step is offered by the caller
			return
		case rAbort:
			w.abortTxn(&tmp, int(st.T))
			yield(st, &tmp, r)
		case rStage:
			if tmp == *s {
				return
			}
			yield(st, &tmp, r)
		default:
			yield(st, &tmp, r)
		}
	}
	for t := 0; t < w.nT; t++ {
		ts := &s.t[t]
		p := w.prog(t)
		if ts.phase != phRun {
			continue
		}
		tt := uint8(t)
		if ts.flags&tfCrashed != 0 {
			for nd := 0; nd < w.nG; nd++ {
				if s.b[bidx(t, nd, 0)].st == stPrepared {
					n := uint8(nd)
					try(Step{T: tt, Kind: skRecover, N: n}, func(ns *state) result { return w.doRecover(ns, t, int(n)) })
				}
			}
			continue
		}
		blocked := false
		progress := false
		switch {
		case p.Hint && ts.flags&tfHintDone == 0:
			if w.mutant == M14HintSnapshotBeforeGate && s.b[bidx(t, p.Origin, 0)].st != stActive {
				try(Step{T: tt, Kind: skHintSnap, N: uint8(p.Origin)}, func(ns *state) result { return w.doHintSnap(ns, t) })
				progress = true
			} else {
				try(Step{T: tt, Kind: skHint, N: uint8(p.Origin)}, func(ns *state) result { return w.doHint(ns, t) })
				tmp = *s
				if r := w.doHint(&tmp, t); r == rBlocked {
					blocked = true
				}
				progress = true
			}
		case !p.Hint && ts.flags&tfOSnap == 0 && len(p.Ops) > 0:
			try(Step{T: tt, Kind: skOSnap, N: uint8(p.Origin)}, func(ns *state) result { return w.doOSnap(ns, t) })
			progress = true
		case ts.next < uint8(len(p.Ops)):
			op := p.Ops[ts.next]
			nd := w.opNode(p, op)
			if w.mutant == M2SnapshotBeforeGate && nd != p.Origin && s.b[bidx(t, nd, 0)].st != stActive && ts.reached&(1<<uint(nd)) == 0 && ts.reached != 0 {
				// the branch is begun (and takes its snapshot) before the gate
				n := uint8(nd)
				try(Step{T: tt, Kind: skBegin, N: n}, func(ns *state) result { return w.doBegin(ns, t, int(n)) })
			}
			tmp = *s
			r := w.doStatement(&tmp, t)
			if r == rBlocked || (r == rStage && tmp == *s) {
				blocked = true
			}
			if r != rBlocked {
				try(Step{T: tt, Kind: skOp, N: uint8(nd), I: ts.next}, func(ns *state) result { return w.doStatement(ns, t) })
			}
			progress = true
		}
		if progress && blocked && ts.flags&tfDecided == 0 {
			try(Step{T: tt, Kind: skTimeout, N: 0}, func(ns *state) result { return rAbort })
		}
		if !w.opsDone(s, t) {
			continue
		}
		// a doomed transaction (a lost savepoint, a failed gate that was caught) can only abort: COMMIT fails at the pre-commit check
		if ts.flags&tfDoomed != 0 && ts.flags&tfDecided == 0 {
			try(Step{T: tt, Kind: skTimeout, N: 0}, func(ns *state) result { return rAbort })
			continue
		}
		// the commit
		var active, prepared int
		for nd := 0; nd < w.nG; nd++ {
			for sess := 0; sess < 2; sess++ {
				switch s.b[bidx(t, nd, sess)].st {
				case stActive:
					active++
				case stPrepared:
					prepared++
				}
			}
		}
		if w.mutant == M11BumpNotAWrite && ts.flags&tfCross != 0 && active+prepared >= 2 && ts.flags&tfDecided == 0 {
			for nd := 0; nd < w.nG; nd++ {
				bi := bidx(t, nd, 0)
				if s.b[bi].st == stActive && s.b[bi].flags&bfWrote == 0 {
					n := uint8(nd)
					try(Step{T: tt, Kind: skCommitEarly, N: n}, func(ns *state) result { return w.doCommitOne(ns, t, int(n)) })
				}
			}
		}
		pending := active + prepared
		switch {
		case ts.flags&tfDecided != 0:
			for nd := 0; nd < w.nG*2; nd++ {
				if s.b[bidx(t, nd%w.nG, nd/w.nG)].st == stPrepared {
					n := uint8(nd)
					try(Step{T: tt, Kind: skCommitPrep, N: n}, func(ns *state) result { return w.doCommitPrep(ns, t, int(n)) })
				}
			}
		case pending == 0:
			try(Step{T: tt, Kind: skDecide, N: 0}, func(ns *state) result { return w.doDecide(ns, t) })
		case pending == 1 && active == 1:
			for nd := 0; nd < w.nG; nd++ {
				if s.b[bidx(t, nd, 0)].st == stActive {
					n := uint8(nd)
					try(Step{T: tt, Kind: skCommitOne, N: n}, func(ns *state) result { return w.doCommitOne(ns, t, int(n)) })
				}
			}
		default:
			remoteActive := 0
			for nd := 0; nd < w.nG; nd++ {
				for sess := 0; sess < 2; sess++ {
					bi := bidx(t, nd, sess)
					if s.b[bi].st == stActive && !(nd == p.Origin && sess == 0) {
						remoteActive++
						{
							n := uint8(nd + sess*w.nG)
							try(Step{T: tt, Kind: skPrep, N: n}, func(ns *state) result { return w.doPrep(ns, t, int(n)) })
						}
					}
				}
			}
			if remoteActive == 0 {
				try(Step{T: tt, Kind: skDecide, N: 0}, func(ns *state) result { return w.doDecide(ns, t) })
			}
		}
	}
	// a crash of the origin of a transaction that has not finished
	if w.crash && s.crashes == 0 {
		for t := 0; t < w.nT; t++ {
			if s.t[t].phase != phRun || s.t[t].flags&tfCrashed != 0 {
				continue
			}
			if w.branchCount(s, t) == 0 {
				continue
			}
			tt := uint8(t)
			try(Step{T: tt, Kind: skCrash, N: 0}, func(ns *state) result { return w.doCrash(ns, t) })
		}
	}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// the explorer

// Outcome is the result of exploring one scenario under one mutant.
type Outcome struct {
	Scenario  string
	Mutant    int
	States    int
	Truncated bool
	Stuck     int
	Violation []Step // the trace of the first counterexample, nil if none
	Final     string // the description of the violating state
	// the liveness observations of mutant 15
	LateWaits, LateWaitUseless int
}

type explorer struct {
	w       *world
	seeds   [2]maphash.Seed
	visited map[[2]uint64]struct{}
	max     int
}

func (e *explorer) key(s *state) [2]uint64 {
	var buf [900]byte
	n := encode(s, e.w, buf[:0])
	var h1, h2 maphash.Hash
	h1.SetSeed(e.seeds[0])
	h2.SetSeed(e.seeds[1])
	h1.Write(n)
	h2.Write(n)
	return [2]uint64{h1.Sum64(), h2.Sum64()}
}

func encode(s *state, w *world, out []byte) []byte {
	out = append(out, byte(s.global), s.crashes)
	for n := 0; n < w.nG; n++ {
		ns := &s.n[n]
		out = append(out, byte(ns.seq), byte(ns.gate))
		for k := 0; k < w.nKeys; k++ {
			if int(w.keyNode[k]) != n {
				continue
			}
			out = append(out, ns.nv[k])
			for i := uint8(0); i < ns.nv[k]; i++ {
				out = append(out, byte(ns.v[k][i].txn), byte(ns.v[k][i].seq))
			}
		}
	}
	for t := 0; t < w.nT; t++ {
		ts := &s.t[t]
		out = append(out, ts.next, ts.phase, ts.reached, byte(ts.flags), byte(ts.flags>>8), byte(ts.osnap))
	}
	for i := range s.b {
		b := &s.b[i]
		if b.st == stNone {
			continue
		}
		out = append(out, byte(i), b.st, byte(b.snap), byte(b.prep), byte(b.commit), byte(b.flags), byte(b.flags>>8), byte(b.reads), byte(b.reads>>8), byte(b.writes), byte(b.writes>>8))
		for k := 0; k < w.nKeys; k++ {
			if b.reads&(1<<uint(k)) != 0 {
				out = append(out, byte(b.rf[k]))
			}
		}
	}
	return out
}

func (s *state) describe(w *world) string {
	var sb strings.Builder
	for t := 0; t < w.nT; t++ {
		ts := &s.t[t]
		fmt.Fprintf(&sb, "T%d phase %d next %d; ", t, ts.phase, ts.next)
	}
	return sb.String()
}

// ExploreOne runs a depth-first search over every interleaving of the steps of the scenario.
func ExploreOne(sc *Scenario, mutant int, crash bool, maxStates int) Outcome {
	w := newWorld(sc, mutant, crash)
	w.strict = mutant == 0
	e := &explorer{w: w, visited: map[[2]uint64]struct{}{}, max: maxStates}
	e.seeds[0], e.seeds[1] = maphash.MakeSeed(), maphash.MakeSeed()
	out := Outcome{Scenario: sc.Name, Mutant: mutant}
	init := w.initial()
	e.visited[e.key(&init)] = struct{}{}
	type frame struct {
		s     state
		succ  []succ
		next  int
		path  Step
		isTop bool
	}
	type stackEnt struct {
		fr *frame
	}
	expand := func(s *state) []succ {
		var l []succ
		w.successors(s, func(st Step, ns *state, r result) { l = append(l, succ{step: st, s: *ns}) })
		return l
	}
	root := &frame{s: init, isTop: true}
	root.succ = expand(&root.s)
	stack := []*frame{root}
	if len(root.succ) == 0 {
		out.States = 1
		return out
	}
	var path []Step
	for len(stack) > 0 {
		fr := stack[len(stack)-1]
		if fr.next >= len(fr.succ) {
			if len(fr.succ) == 0 {
				// terminal
				ok := true
				for t := 0; t < w.nT; t++ {
					if fr.s.t[t].phase == phRun {
						ok = false
					}
				}
				if !ok {
					out.Stuck++
				}
			}
			stack = stack[:len(stack)-1]
			if len(path) > 0 {
				path = path[:len(path)-1]
			}
			continue
		}
		sc := fr.succ[fr.next]
		fr.next++
		k := e.key(&sc.s)
		if _, seen := e.visited[k]; seen {
			continue
		}
		e.visited[k] = struct{}{}
		out.States++
		path = append(path, sc.step)
		if w.cycle(&sc.s) {
			out.Violation = append([]Step(nil), path...)
			out.Final = sc.s.describe(w)
			out.LateWaits, out.LateWaitUseless = w.lateWaits, w.lateWaitUseless
			return out
		}
		if out.States >= e.max {
			out.Truncated = true
			out.LateWaits, out.LateWaitUseless = w.lateWaits, w.lateWaitUseless
			return out
		}
		nf := &frame{s: sc.s}
		nf.succ = expand(&nf.s)
		stack = append(stack, nf)
	}
	out.LateWaits, out.LateWaitUseless = w.lateWaits, w.lateWaitUseless
	return out
}

type succ struct {
	step Step
	s    state
}
