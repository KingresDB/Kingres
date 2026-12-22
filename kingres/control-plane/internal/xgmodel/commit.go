// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgmodel

// The commit protocol: one-phase commit of a single branch, and the two-phase commit of a transaction with several branches (PREPARE of the remote
// ones, the local commit as the decision, COMMIT PREPARED), with the crash of the origin and the recovery that finishes what it left prepared.

func (w *world) opsDone(s *state, t int) bool {
	return s.t[t].next >= uint8(len(w.prog(t).Ops)) && (!w.prog(t).Hint || s.t[t].flags&tfHintDone != 0)
}

// localBranch returns the index of the branch on the origin node if it exists.
func (w *world) localBranch(s *state, t int) (int, bool) {
	bi := bidx(t, w.prog(t).Origin, 0)
	return bi, s.b[bi].st == stActive || s.b[bi].st == stPrepared || s.b[bi].st == stCommitted
}

func (w *world) doPrep(s *state, t, n int) result {
	nd, sess := n%w.nG, n/w.nG
	bi := bidx(t, nd, sess)
	b := &s.b[bi]
	if w.preCommit(s, bi) {
		return rAbort
	}
	s.n[nd].seq++
	b.prep = s.n[nd].seq
	b.st = stPrepared
	if w.mutant == M4GateReleasedAtPrepare {
		w.releaseGate(s, bi)
	}
	return rOK
}

// doDecide: every remote branch is prepared; the local branch commits, which is the decision (or, with no local branch, the decision row is written).
func (w *world) doDecide(s *state, t int) result {
	if lb, ok := w.localBranch(s, t); ok && s.b[lb].st == stActive {
		if w.preCommit(s, lb) {
			return rAbort
		}
		w.commitBranch(s, lb, false)
	}
	s.t[t].flags |= tfDecided
	w.finishIfAllCommitted(s, t)
	return rOK
}

func (w *world) doCommitPrep(s *state, t, n int) result {
	nd, sess := n%w.nG, n/w.nG
	bi := bidx(t, nd, sess)
	_ = nd
	b := &s.b[bi]
	if w.mutant == M5GateReleasedBeforeVisible && b.flags&bfGateGone == 0 {
		// the gate is let go first; the commit becomes visible in a later step
		w.releaseGate(s, bi)
		b.flags |= bfGateGone
		return rOK
	}
	w.commitBranch(s, bi, true)
	w.finishIfAllCommitted(s, t)
	return rOK
}

func (w *world) doCommitOne(s *state, t, nd int) result {
	bi := bidx(t, nd, 0)
	if w.preCommit(s, bi) {
		return rAbort
	}
	w.commitBranch(s, bi, false)
	last := true
	for n2 := 0; n2 < w.nG; n2++ {
		for sess := 0; sess < 2; sess++ {
			if st := s.b[bidx(t, n2, sess)].st; st == stActive || st == stPrepared {
				last = false
			}
		}
	}
	if last {
		s.t[t].flags |= tfDecided
	}
	w.finishIfAllCommitted(s, t)
	return rOK
}

func (w *world) doCrash(s *state, t int) result {
	ts := &s.t[t]
	ts.flags |= tfCrashed
	s.crashes++
	prepared := false
	for nd := 0; nd < w.nG; nd++ {
		for sess := 0; sess < 2; sess++ {
			bi := bidx(t, nd, sess)
			switch s.b[bi].st {
			case stActive:
				w.releaseGate(s, bi)
				s.b[bi].st = stAborted
			case stPrepared:
				prepared = true
			}
		}
	}
	if s.global == int8(t) {
		s.global = -1
	}
	if !prepared {
		if ts.flags&tfDecided != 0 {
			ts.phase = phDone
		} else {
			ts.phase = phAborted
		}
	}
	return rOK
}

// doRecover finishes one prepared branch of a crashed origin: commit it if the decision was made, roll it back otherwise.
func (w *world) doRecover(s *state, t, nd int) result {
	for sess := 0; sess < 2; sess++ {
		bi := bidx(t, nd, sess)
		if s.b[bi].st != stPrepared {
			continue
		}
		if s.t[t].flags&tfDecided != 0 {
			w.commitBranch(s, bi, true)
		} else {
			w.releaseGate(s, bi)
			s.b[bi].st = stAborted
		}
	}
	for n2 := 0; n2 < w.nG; n2++ {
		for sess := 0; sess < 2; sess++ {
			if s.b[bidx(t, n2, sess)].st == stPrepared {
				return rOK
			}
		}
	}
	if s.t[t].flags&tfDecided != 0 {
		s.t[t].phase = phDone
	} else {
		s.t[t].phase = phAborted
	}
	return rOK
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// the global graph

// cycle reports whether the committed transactions have a dependency cycle: wr, ww and rw edges of every node, the counter rows included.
func (w *world) cycle(s *state) bool {
	// atomicity: no transaction has a committed branch and an aborted one (a cross-group transaction must commit or abort as a whole)
	for t := 0; t < w.nT; t++ {
		var c, a bool
		for nd := 0; nd < w.nG; nd++ {
			for sess := 0; sess < 2; sess++ {
				switch s.b[bidx(t, nd, sess)].st {
				case stCommitted:
					c = true
				case stAborted:
					a = true
				}
			}
		}
		if c && a {
			return true
		}
	}
	var adj [MaxT]uint8
	for nd := 0; nd < w.nG; nd++ {
		for k := 0; k < w.nKeys; k++ {
			if int(w.keyNode[k]) != nd {
				continue
			}
			if !w.strict && w.isCounter(k) {
				continue // a cycle through the counter rows only is not a cycle of the data the application sees
			}
			nv := int(s.n[nd].nv[k])
			for i := 1; i < nv; i++ {
				a, b := s.n[nd].v[k][i-1].txn, s.n[nd].v[k][i].txn
				if a != b {
					adj[a] |= 1 << uint(b)
				}
			}
			for t := 0; t < w.nT; t++ {
				for sess := 0; sess < 2; sess++ {
					b := &s.b[bidx(t, nd, sess)]
					if b.st != stCommitted || b.reads&(1<<uint(k)) == 0 {
						continue
					}
					rf := int(b.rf[k])
					if rf >= 0 {
						if c := int(s.n[nd].v[k][rf].txn); c != t {
							adj[c] |= 1 << uint(t)
						}
					}
					if rf+1 < nv {
						if c := int(s.n[nd].v[k][rf+1].txn); c != t {
							adj[t] |= 1 << uint(c)
						}
					}
				}
			}
		}
	}
	// transitive closure over at most four vertices
	for k := 0; k < w.nT; k++ {
		for i := 0; i < w.nT; i++ {
			if adj[i]&(1<<uint(k)) != 0 {
				adj[i] |= adj[k]
			}
		}
	}
	for i := 0; i < w.nT; i++ {
		if adj[i]&(1<<uint(i)) != 0 {
			return true
		}
	}
	return false
}

func (w *world) isCounter(k int) bool { return k >= w.nData && k < w.nData+w.nG }
