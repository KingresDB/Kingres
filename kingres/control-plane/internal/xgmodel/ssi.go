// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgmodel

// The node-local SSI of the model: assumption A1 of the design as an abort rule on dangerous structures, ported from the decision procedure of
// predicate.c (OnConflict_CheckForSerializationFailure at the creation of an rw-edge, PreCommit_CheckForSerializationFailure at the commit attempt),
// with the prepared state and the read-only exemption, and without summarisation (the plan's T2 covers that on a real node).

func (b *branch) live() bool      { return b.st == stActive || b.st == stPrepared || b.st == stCommitted }
func (b *branch) doomed() bool    { return b.flags&bfDoomed != 0 }
func (b *branch) ro() bool        { return b.flags&bfRO != 0 }
func (b *branch) committed() bool { return b.st == stCommitted }

// isPrep is PG's SxactIsPrepared: the flag stays set when the transaction commits.
func (b *branch) isPrep() bool { return b.st == stPrepared || b.st == stCommitted }

// rw reports whether the branch a has an anti-dependency to the branch b on one node: a read something that b wrote and a does not see b's version.
func rw(s *state, a, b int) bool {
	if a == b || bNode(a) != bNode(b) {
		return false
	}
	A, B := &s.b[a], &s.b[b]
	if !A.live() || !B.live() || A.doomed() || B.doomed() {
		return false
	}
	if A.reads&B.writes == 0 {
		return false
	}
	if B.st == stCommitted && B.commit <= A.snap {
		return false // b's version is in a's snapshot: a read it (a wr edge), no anti-dependency
	}
	if A.st == stCommitted && A.commit <= B.snap {
		return false // the writer began after the reader committed: PostgreSQL creates no conflict (CheckTargetForConflictsIn: its snapshot xmin does not precede finishedBefore)
	}
	return true
}

// branchesOf returns the branch indexes of a node that exist.
func nodeBranches(s *state, n int, nT int, out *[MaxT * 2]int) int {
	c := 0
	for t := 0; t < nT; t++ {
		for sess := 0; sess < 2; sess++ {
			bi := bidx(t, n, sess)
			if s.b[bi].st != stNone && s.b[bi].st != stAborted {
				out[c] = bi
				c++
			}
		}
	}
	return c
}

// edgeSet is the set of rw edges on one node as a bit matrix over the branch indexes of the node's slots (t*2+sess).
type edgeSet [MaxT * 2]uint8

func slot(b int) int { return bTxn(b)*2 + bSess(b) }

func (w *world) edges(s *state, n int) edgeSet {
	var es edgeSet
	var bs [MaxT * 2]int
	c := nodeBranches(s, n, w.nT, &bs)
	for i := 0; i < c; i++ {
		for j := 0; j < c; j++ {
			if rw(s, bs[i], bs[j]) {
				es[slot(bs[i])] |= 1 << uint(slot(bs[j]))
			}
		}
	}
	return es
}

func branchOfSlot(n, sl int) int { return bidx(sl/2, n, sl%2) }

func (w *world) conflictsOut(s *state, b int, f func(c int)) {
	n := bNode(b)
	var bs [MaxT * 2]int
	c := nodeBranches(s, n, w.nT, &bs)
	for i := 0; i < c; i++ {
		if rw(s, b, bs[i]) {
			f(bs[i])
		}
	}
}

func (w *world) conflictsIn(s *state, b int, f func(a int)) {
	n := bNode(b)
	var bs [MaxT * 2]int
	c := nodeBranches(s, n, w.nT, &bs)
	for i := 0; i < c; i++ {
		if rw(s, bs[i], b) {
			f(bs[i])
		}
	}
}

// onConflict is called when the rw-edge reader -> writer has just come into existence by an operation of the branch actor. It reports that the actor
// must abort; otherwise it may doom the writer.
func (w *world) onConflict(s *state, reader, writer, actor int) (abortActor bool) {
	if w.mutant == M10WeakSSI {
		return false // the weakened rule looks only when a pivot commits
	}
	R, W := &s.b[reader], &s.b[writer]
	failure := false
	// a committed writer that had an out-conflict to a transaction that committed before it
	if W.committed() && !W.ro() {
		w.conflictsOut(s, writer, func(c int) {
			if s.b[c].committed() && s.b[c].commit < W.commit {
				failure = true
			}
		})
	}
	// the writer is a pivot with a prepared (or committed) T2 that commits first
	if !failure {
		w.conflictsOut(s, writer, func(c int) {
			C := &s.b[c]
			if failure || !C.isPrep() {
				return
			}
			if (!R.committed() || C.prep <= R.commit) && (!W.committed() || C.prep <= W.commit) && (!R.ro() || C.prep <= R.snap) {
				failure = true
			}
		})
	}
	// the reader is a pivot with a writer that is prepared or committed
	if !failure && W.isPrep() && !R.ro() {
		w.conflictsIn(s, reader, func(t0 int) {
			T0 := &s.b[t0]
			if failure || T0.doomed() {
				return
			}
			if (!T0.committed() || T0.commit >= W.prep) && (!T0.ro() || T0.snap >= W.prep) {
				failure = true
			}
		})
	}
	if !failure {
		return false
	}
	if actor == writer {
		return true
	}
	if W.isPrep() {
		return true // the writer cannot be aborted any more: the actor is the reader
	}
	W.flags |= bfDoomed
	return false
}

// preCommit is the check at the commit attempt (PREPARE or one-phase commit) of branch x. It reports that x must abort.
func (w *world) preCommit(s *state, x int) (abort bool) {
	X := &s.b[x]
	if X.doomed() {
		return true
	}
	if w.mutant == M10WeakSSI {
		// only when x is a pivot: a reader exists and an out-conflict transaction has already committed
		hasIn := false
		w.conflictsIn(s, x, func(int) { hasIn = true })
		out := false
		w.conflictsOut(s, x, func(c int) {
			if s.b[c].committed() {
				out = true
			}
		})
		return hasIn && out
	}
	w.conflictsIn(s, x, func(near int) {
		if abort {
			return
		}
		N := &s.b[near]
		if N.committed() || N.doomed() {
			return
		}
		done := false
		w.conflictsIn(s, near, func(far int) {
			if done || abort {
				return
			}
			F := &s.b[far]
			if far == x || (!F.committed() && !F.ro() && !F.doomed()) {
				if N.st == stPrepared {
					abort = true
					return
				}
				N.flags |= bfDoomed
				done = true
			}
		})
	})
	return abort
}
