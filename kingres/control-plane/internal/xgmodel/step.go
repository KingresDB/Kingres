// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgmodel

import "fmt"

// StepKind is the kind of one atomic step of the model.
type StepKind uint8

const (
	skOSnap       StepKind = iota // the origin session takes its snapshot (the first statement starts)
	skHint                        // SET LOCAL kingres_shard.cross_group = on: local gate, snapshot, bump
	skHintSnap                    // mutant 14: the snapshot of the hint, before the gate
	skBegin                       // mutant 2: a remote branch is begun and takes its snapshot before the gate
	skOp                          // the next statement
	skPrep                        // PREPARE of one remote branch
	skDecide                      // the local commit, which is the decision
	skCommitPrep                  // COMMIT PREPARED of one branch
	skVisible                     // mutant 5: the commit becomes visible after the gate was released
	skCommitOne                   // a one-phase commit of the only branch
	skCommitEarly                 // mutant 11: a branch without data writes commits one-phase at once
	skTimeout                     // a wait ends by its timeout: the transaction fails with 40001
	skCrash                       // the origin of the transaction crashes
	skRecover                     // recovery finishes one prepared branch of a crashed origin
)

// Step is one step: a transaction, a kind and a node (for the steps that name one).
type Step struct {
	T    uint8
	Kind StepKind
	N    uint8
	I    uint8 // the statement index of an skOp step
}

func (st Step) String() string {
	names := []string{"snapshot-of-origin", "hint", "hint-snapshot", "begin-branch", "statement", "prepare", "decide-and-commit-local", "commit-prepared", "make-visible", "commit-one-phase", "commit-early", "wait-timeout", "crash-of-origin", "recover"}
	return fmt.Sprintf("T%d %s node %d", st.T, names[st.Kind], st.N)
}

type result uint8

const (
	rOK      result = iota
	rBlocked        // not enabled now (waits)
	rAbort          // the transaction fails (the caller aborts it)
	rStage          // the state changed (late gates taken) but the statement is not done: the wait for the fresh gate goes on
)

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// helpers

func (w *world) prog(t int) *Prog { return &w.sc.Progs[t] }

func (w *world) opNode(p *Prog, op Op) int {
	if op.Flags&FRef != 0 {
		return op.Key // the replica of the reference table is named by its node
	}
	return int(w.keyNode[op.Key])
}

func (w *world) opKey(p *Prog, op Op) int {
	if op.Flags&FRef != 0 {
		return w.refKey[op.Key]
	}
	return op.Key
}

func (w *world) branchCount(s *state, t int) (n int) {
	for nd := 0; nd < w.nG; nd++ {
		for sess := 0; sess < 2; sess++ {
			if st := s.b[bidx(t, nd, sess)].st; st == stActive || st == stPrepared || st == stCommitted {
				n++
			}
		}
	}
	return n
}

func (w *world) releaseGate(s *state, bi int) {
	b := &s.b[bi]
	if b.flags&bfGate != 0 {
		nd := bNode(bi)
		if s.n[nd].gate == int8(bTxn(bi)) {
			s.n[nd].gate = -1
		}
		b.flags &^= bfGate
	}
}

func (w *world) latestSeq(s *state, nd, key int) int8 {
	c := s.n[nd].nv[key]
	if c == 0 {
		return -1
	}
	return s.n[nd].v[key][c-1].seq
}

// visibleIndex is the index of the last version of the key that the snapshot sees, -1 for the initial one.
func (w *world) visibleIndex(s *state, nd, key int, snap int8) int8 {
	idx := int8(-1)
	for i := uint8(0); i < s.n[nd].nv[key]; i++ {
		if s.n[nd].v[key][i].seq <= snap {
			idx = int8(i)
		}
	}
	return idx
}

// abortTxn ends the transaction before its decision: every branch is rolled back, gates are released.
func (w *world) abortTxn(s *state, t int) {
	for nd := 0; nd < w.nG; nd++ {
		for sess := 0; sess < 2; sess++ {
			bi := bidx(t, nd, sess)
			b := &s.b[bi]
			if b.st == stActive || b.st == stPrepared {
				w.releaseGate(s, bi)
				b.st = stAborted
			}
		}
	}
	if s.global == int8(t) {
		s.global = -1
	}
	s.t[t].flags &^= tfGlobal
	s.t[t].phase = phAborted
}

// install makes the writes of a branch visible: it appends a version to every key it wrote.
func (w *world) install(s *state, bi int) {
	b := &s.b[bi]
	nd := bNode(bi)
	t := bTxn(bi)
	for k := 0; k < w.nKeys; k++ {
		if b.writes&(1<<uint(k)) != 0 {
			ns := &s.n[nd]
			if ns.nv[k] < MaxV {
				ns.v[k][ns.nv[k]] = ver{txn: int8(t), seq: b.commit}
				ns.nv[k]++
			}
		}
	}
}

// commitBranch is the commit of a branch that has passed its check: sequence numbers, versions, the gate, the read-only mark.
func (w *world) commitBranch(s *state, bi int, prepared bool) {
	b := &s.b[bi]
	nd := bNode(bi)
	if !prepared {
		s.n[nd].seq++
		b.prep = s.n[nd].seq
	}
	s.n[nd].seq++
	b.commit = s.n[nd].seq
	b.st = stCommitted
	if b.flags&(bfWrote|bfBumped) == 0 {
		b.flags |= bfRO // an implicit read-only transaction
	}
	w.install(s, bi)
	w.releaseGate(s, bi)
}

func (w *world) finishIfAllCommitted(s *state, t int) {
	for nd := 0; nd < w.nG; nd++ {
		for sess := 0; sess < 2; sess++ {
			if st := s.b[bidx(t, nd, sess)].st; st == stActive || st == stPrepared {
				return
			}
		}
	}
	s.t[t].phase = phDone
	if s.global == int8(t) {
		s.global = -1
	}
}

// bump does what xg_enter does: it fails if a gate holder committed after the snapshot, otherwise it updates the counter row.
func (w *world) bump(s *state, bi int, check bool) result {
	b := &s.b[bi]
	nd := bNode(bi)
	ck := w.ctrKey[nd]
	if check && b.flags&bfNoCheck == 0 && w.latestSeq(s, nd, ck) > b.snap {
		return rAbort
	}
	b.writes |= 1 << uint(ck)
	b.flags |= bfBumped
	return rOK
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// the gates

// lateGate is the late gate of a branch that already has its snapshot: NOWAIT, then the bump with the check.
func (w *world) lateGate(s *state, bi, t int) result {
	nd := bNode(bi)
	b := &s.b[bi]
	if g := s.n[nd].gate; g != -1 && g != int8(t) {
		if w.mutant == M15LateGateWaits {
			s.t[t].flags |= tfLateWait
			return rStage
		}
		return rAbort
	}
	s.n[nd].gate = int8(t)
	b.flags |= bfGate | bfLate
	waited := s.t[t].flags&tfLateWait != 0
	s.t[t].flags &^= tfLateWait
	if waited {
		w.lateWaits++
	}
	if w.mutant == M1NoLateCheck {
		return rOK
	}
	if b.ro() && w.mutant == M17ReadOnlyBranchSkipsBump {
		return rOK // a declared READ ONLY branch cannot bump; the mutant lets it skip
	}
	r := w.bump(s, bi, true)
	if waited && r == rAbort {
		w.lateWaitUseless++
	}
	return r
}

// freshGate is the gate of a branch begun by the extension: wait for it, then the snapshot, then the bump. The branch must not exist yet (or, in
// the mutants that take the snapshot first, exists without a gate).
func (w *world) freshGate(s *state, t, nd int, existing bool) (bi int, r result) {
	bi = bidx(t, nd, 0)
	if g := s.n[nd].gate; g != -1 && g != int8(t) {
		return bi, rBlocked
	}
	b := &s.b[bi]
	if !existing {
		b.st = stActive
		b.snap = s.n[nd].seq
		if w.prog(t).DeclRO {
			b.flags |= bfRO
		}
	} else {
		b.flags |= bfNoCheck // the snapshot is older than the gate: the mutant has no check to make it safe
	}
	s.n[nd].gate = int8(t)
	b.flags |= bfGate
	if b.ro() && w.mutant == M17ReadOnlyBranchSkipsBump {
		return bi, rOK
	}
	return bi, w.bump(s, bi, true)
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// the statement

func (w *world) newBranch(s *state, t, nd, sess int, snap int8) int {
	bi := bidx(t, nd, sess)
	b := &s.b[bi]
	b.st = stActive
	b.snap = snap
	if w.prog(t).DeclRO {
		b.flags |= bfRO
	}
	return bi
}

// doRW runs the read or write of a statement on a branch, with the creation of rw-edges and the SSI rule. It reports blocked, abort or ok.
func (w *world) doRW(s *state, t, bi int, op Op) result {
	b := &s.b[bi]
	nd := bNode(bi)
	key := w.opKey(w.prog(t), op)
	bit := uint16(1) << uint(key)
	before := w.edges(s, nd)
	if op.Write {
		// the row is locked by another transaction that has not finished: wait
		for ot := 0; ot < w.nT; ot++ {
			for sess := 0; sess < 2; sess++ {
				oi := bidx(ot, nd, sess)
				if oi == bi || s.b[oi].writes&bit == 0 {
					continue
				}
				if s.b[oi].st == stActive || s.b[oi].st == stPrepared {
					return rBlocked
				}
			}
		}
		if w.latestSeq(s, nd, key) > b.snap {
			return rAbort // first committer wins
		}
		b.writes |= bit
		b.flags |= bfWrote
	} else if b.writes&bit == 0 {
		if b.reads&bit == 0 {
			b.rf[key] = w.visibleIndex(s, nd, key, b.snap)
		}
		b.reads |= bit
	}
	after := w.edges(s, nd)
	for i := 0; i < MaxT*2; i++ {
		newE := after[i] &^ before[i]
		for j := 0; j < MaxT*2; j++ {
			if newE&(1<<uint(j)) != 0 {
				if w.onConflict(s, branchOfSlot(nd, i), branchOfSlot(nd, j), bi) {
					return rAbort
				}
			}
		}
	}
	return rOK
}

// doStatement executes the next statement of transaction t.
func (w *world) doStatement(s *state, t int) result {
	p := w.prog(t)
	ts := &s.t[t]
	op := p.Ops[ts.next]
	nd := w.opNode(p, op)
	if ts.flags&tfDoomed != 0 {
		return rAbort
	}
	note := true
	if op.Flags&FRef != 0 && !op.Write && w.mutant == M8RefReadNotCounted {
		note = false
	}
	if note && ts.flags&tfLatched == 0 {
		ts.flags |= tfLatched
		if p.Move && w.mutant == M9MoveNotCrossGroup {
			ts.flags |= tfWarn // the cut-over is not a transaction of the mode
		}
	}
	if op.Flags&FWarn != 0 && w.mutant == M13ModeNotLatched {
		ts.flags |= tfWarn
	}
	enforce := ts.flags&tfWarn == 0
	if w.mutant == M3ReadOnlyNotGated && enforce {
		ro := true
		for _, o := range p.Ops {
			if o.Write {
				ro = false
			}
		}
		if ro {
			enforce = false
		}
	}
	bi := bidx(t, nd, 0)
	if op.Flags&FRole2 != 0 && s.b[bi].st == stActive {
		if w.mutant != M12SecondSession {
			if enforce {
				return rAbort // 0A000: a cross-group transaction cannot use two roles on one node
			}
		} else {
			// the mutant: a second session with its own snapshot and no gate of its own
			bi = bidx(t, nd, 1)
			if s.b[bi].st != stActive {
				w.newBranch(s, t, nd, 1, s.n[nd].seq)
			}
			return w.finishStatement(s, t, bi, op, [MaxN]bool{})
		}
	}
	exists := s.b[bi].st == stActive
	plainSnap := func() int8 {
		if nd == p.Origin && ts.flags&tfOSnap != 0 {
			return ts.osnap
		}
		return s.n[nd].seq
	}
	var late [MaxN]bool
	newGroup := note && ts.reached&(1<<uint(nd)) == 0
	switch {
	case !enforce || !note:
		if !exists {
			w.newBranch(s, t, nd, 0, plainSnap())
		}
		if note {
			ts.reached |= 1 << uint(nd)
		}
	case !newGroup:
		if !exists {
			w.newBranch(s, t, nd, 0, plainSnap())
		}
	case w.mutant == M6NaiveClusterLock:
		// one cluster lock at the second group, held to the end, nothing per group
		if ts.reached != 0 && ts.flags&tfGlobal == 0 {
			if s.global != -1 && s.global != int8(t) {
				return rBlocked
			}
			s.global = int8(t)
			ts.flags |= tfGlobal | tfCross
		}
		if !exists {
			w.newBranch(s, t, nd, 0, plainSnap())
		}
		ts.reached |= 1 << uint(nd)
	case ts.flags&tfCross != 0:
		// already cross-group: a new group
		lateNew := nd == p.Origin && !p.Hint // the local branch has the snapshot of the first statement
		if lateNew {
			if !exists {
				w.newBranch(s, t, nd, 0, ts.osnap)
			}
			if r := w.lateGate(s, bi, t); r != rOK {
				if r != rAbort || op.Flags&FCatch == 0 {
					return r
				}
				return w.caught(s, t, bi, nd)
			}
			late[nd] = true
		} else if r := w.freshBranch(s, t, nd); r != rOK {
			return r
		}
		ts.reached |= 1 << uint(nd)
	case ts.reached == 0:
		// the first group of a transaction that has not declared itself: a plain branch
		if !exists {
			w.newBranch(s, t, nd, 0, plainSnap())
		}
		ts.reached |= 1 << uint(nd)
	default:
		// the second group: the transaction becomes cross-group
		if p.DeclRO && w.mutant != M17ReadOnlyBranchSkipsBump {
			return rAbort // 0A000
		}
		lateNew := nd == p.Origin && !p.Hint
		if ts.flags&tfStage1 == 0 {
			for n2 := 0; n2 < w.nG; n2++ {
				bn := bidx(t, n2, 0)
				have := s.b[bn].st == stActive
				if !have && !(n2 == nd && lateNew) {
					continue
				}
				if !have {
					w.newBranch(s, t, n2, 0, ts.osnap)
				}
				if r := w.lateGate(s, bn, t); r != rOK {
					if r != rAbort || op.Flags&FCatch == 0 {
						return r
					}
					return w.caught(s, t, bn, nd)
				}
				late[n2] = true
			}
			ts.flags |= tfCross
		}
		if !lateNew {
			if r := w.freshBranch(s, t, nd); r != rOK {
				if r == rBlocked {
					ts.flags |= tfStage1 // the late gates are taken; the wait for the fresh gate goes on
					return rStage
				}
				return r
			}
		}
		ts.flags &^= tfStage1
		ts.reached |= 1 << uint(nd)
	}
	return w.finishStatement(s, t, bi, op, late)
}

// freshBranch begins a remote branch of a cross-group transaction: the gate, then the snapshot, then the bump.
func (w *world) freshBranch(s *state, t, nd int) result {
	bi := bidx(t, nd, 0)
	exists := s.b[bi].st == stActive
	if w.mutant == M2SnapshotBeforeGate && !exists {
		return rBlocked // skBegin takes the snapshot first
	}
	_, r := w.freshGate(s, t, nd, exists)
	return r
}

// caught is a late gate that failed inside a statement whose error the application catches in a savepoint: the statement is skipped. Unmutated, the
// failure dooms the transaction (the next statement fails); in mutant 16 it does not.
func (w *world) caught(s *state, t, bi, nd int) result {
	if w.mutant != M16FailedGateCaught {
		s.t[t].flags |= tfDoomed
	} else {
		// the mutant: the extension has already noted the new group and the cross-group state when the error is caught, and the gate that was
		// taken inside the rolled back statement is gone; the transaction goes on with no gate and no check on that group
		ts := &s.t[t]
		ts.reached |= 1 << uint(nd)
		ts.flags |= tfCross
		b := &s.b[bi]
		if b.flags&bfGate != 0 {
			w.releaseGate(s, bi)
		}
	}
	// the lock was not taken (busy) or the bump failed after the lock: either way the branch is left without a usable gate in the mutant
	s.t[t].next++
	return rOK
}

// finishStatement runs the read or write and applies a rolled back savepoint.
func (w *world) finishStatement(s *state, t, bi int, op Op, late [MaxN]bool) result {
	p := w.prog(t)
	ts := &s.t[t]
	for n2 := 0; n2 < w.nG; n2++ {
		if late[n2] {
			s.b[bidx(t, n2, 0)].flags |= bfLate
		}
	}
	if r := w.doRW(s, t, bi, op); r != rOK {
		return r
	}
	if op.Flags&FSP != 0 {
		// the statement ran in a savepoint that is rolled back: its writes are undone, the gates taken inside it are lost
		if op.Write {
			s.b[bi].writes &^= 1 << uint(w.opKey(p, op))
		}
		lost := false
		for n2 := 0; n2 < w.nG; n2++ {
			bn := bidx(t, n2, 0)
			if s.b[bn].flags&bfLate != 0 && s.b[bn].flags&bfGate != 0 {
				lost = true
				if w.mutant == M7SavepointNoDoom {
					w.releaseGate(s, bn)
				}
			}
		}
		if lost && w.mutant != M7SavepointNoDoom {
			ts.flags |= tfDoomed
		}
	}
	for n2 := 0; n2 < w.nG; n2++ {
		s.b[bidx(t, n2, 0)].flags &^= bfLate
	}
	ts.next++
	return rOK
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// the hint and the origin's snapshot

func (w *world) doOSnap(s *state, t int) result {
	p := w.prog(t)
	s.t[t].osnap = s.n[p.Origin].seq
	s.t[t].flags |= tfOSnap
	return rOK
}

func (w *world) doHint(s *state, t int) result {
	p := w.prog(t)
	ts := &s.t[t]
	nd := p.Origin
	if p.DeclRO && w.mutant != M17ReadOnlyBranchSkipsBump {
		return rAbort // 0A000: a declared READ ONLY transaction cannot be cross-group
	}
	if ts.flags&tfWarn == 0 && w.mutant == M9MoveNotCrossGroup && p.Move {
		ts.flags |= tfWarn
	}
	if ts.flags&tfWarn != 0 {
		ts.flags |= tfHintDone
		return rOK
	}
	if g := s.n[nd].gate; g != -1 && g != int8(t) {
		return rBlocked
	}
	bi := bidx(t, nd, 0)
	existing := s.b[bi].st == stActive
	if !existing {
		w.newBranch(s, t, nd, 0, s.n[nd].seq)
	} else {
		s.b[bi].flags |= bfNoCheck
	}
	s.n[nd].gate = int8(t)
	s.b[bi].flags |= bfGate
	ts.osnap = s.b[bi].snap
	ts.flags |= tfOSnap | tfHintDone | tfCross | tfLatched
	ts.reached |= 1 << uint(nd)
	if s.b[bi].ro() && w.mutant == M17ReadOnlyBranchSkipsBump {
		return rOK
	}
	return w.bump(s, bi, true)
}

func (w *world) doHintSnap(s *state, t int) result {
	p := w.prog(t)
	bi := w.newBranch(s, t, p.Origin, 0, s.n[p.Origin].seq)
	_ = bi
	s.t[t].osnap = s.n[p.Origin].seq
	return rOK
}

func (w *world) doBegin(s *state, t, nd int) result {
	w.newBranch(s, t, nd, 0, s.n[nd].seq)
	return rOK
}
