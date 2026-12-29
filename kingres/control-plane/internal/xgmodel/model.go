// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package xgmodel is the exhaustive explorer of a small model of the design of issue 99 (test plan T0).
//
// The model has per-node snapshot isolation with first-committer-wins, the SSI rule of the design's assumption A1 as a node-local abort rule on
// dangerous structures (a port of the decision procedure of predicate.c, with prepared transactions and the read-only exemption, without
// summarisation), the group gates (exclusive, held until the branch has committed, kept by prepared branches), the epoch counter row, fresh and late
// branches, one-phase and two-phase commit, a crash of the origin at every step, and a lost-subtransaction step. It explores every interleaving of
// the steps of a set of transactions, and checks that the union graph of the committed transactions is acyclic. The seventeen mutants of the test
// plan each change one rule of the mechanism; every one must produce a counterexample.
//
// The model is written from the design and the test plan only.
package xgmodel

// Limits of the state. They are fixed arrays so that a state is a value that can be copied and hashed cheaply.
const (
	MaxT = 4  // transactions
	MaxN = 3  // nodes (groups)
	MaxK = 12 // keys: data keys, one counter key per node, one reference replica per node
	MaxV = 6  // versions of one key
	MaxB = MaxT * MaxN * 2
	inf  = 127
)

// Branch status.
const (
	stNone = iota
	stActive
	stPrepared
	stCommitted
	stAborted
)

// Transaction phase.
const (
	phRun = iota
	phDone
	phAborted
)

// Branch flags.
const (
	bfDoomed = 1 << iota
	bfRO
	bfGate     // holds the gate of its node
	bfBumped   // the counter row was updated
	bfWrote    // data writes
	bfLate     // gate taken late in the current operation (lost with a rolled back savepoint)
	bfGateGone // mutant 5: the gate was released before the commit became visible
	bfNoCheck  // mutant 2/14: the snapshot is older than the gate
)

// Transaction flags.
const (
	tfCross    = 1 << iota
	tfWarn     // the latched mode is not enforce
	tfLatched  // the mode has been latched
	tfOSnap    // the origin's snapshot has been taken
	tfHintDone // the hint step was done
	tfDoomed   // a lost savepoint or a caught failure doomed the transaction
	tfCrashed  // the origin crashed
	tfDecided  // the decision to commit was made (the local branch committed, or the decision was logged)
	tfGlobal   // mutant 6: holds the global lock
	tfStage1   // late gates done, waiting for the fresh gate of the new group
	tfLateWait // mutant 15: a late gate waits for its holder
)

type ver struct{ txn, seq int8 }

type nodeState struct {
	seq  int8
	gate int8 // transaction that holds the gate, -1 none
	nv   [MaxK]uint8
	v    [MaxK][MaxV]ver
}

type branch struct {
	st                 uint8
	snap, prep, commit int8
	flags              uint16
	reads, writes      uint16
	rf                 [MaxK]int8 // version index read of a key (-1 the initial one)
}

type txnState struct {
	next, phase uint8
	reached     uint8 // mask of nodes noted
	flags       uint16
	osnap       int8
}

type state struct {
	n       [MaxN]nodeState
	b       [MaxB]branch
	t       [MaxT]txnState
	global  int8 // mutant 6: holder of the global lock, -1 none
	crashes uint8
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// the program

// Op flags.
const (
	FRef   = 1 << iota // a read of a reference table (counts as the local group); a write goes to the replica of one node (the scenario lists one op per node)
	FRole2             // runs in a second session of the node (a role switch)
	FSP                // runs inside a savepoint that is rolled back right after it
	FCatch             // an error of the reach is caught by the application (savepoint) and the statement skipped
	FWarn              // SET LOCAL ... serializable_across_groups = 'warn' just before this operation
)

// Op is one statement of a transaction on one key.
type Op struct {
	Key   int
	Write bool
	Flags int
}

// Prog is the program of one transaction.
type Prog struct {
	Origin int
	Hint   bool
	DeclRO bool // declared READ ONLY
	Move   bool // the cut-over of a bucket move (a cross-group transaction of the mode)
	Ops    []Op
}

// Scenario is a set of programs over a set of keys.
type Scenario struct {
	Name    string
	G       int   // nodes
	KeyNode []int // the node of every data key; reference replicas and counters are added by the model
	Progs   []Prog
	Note    string
}

// Mutant numbers (the list of the test plan T0).
const (
	M1NoLateCheck = iota + 1
	M2SnapshotBeforeGate
	M3ReadOnlyNotGated
	M4GateReleasedAtPrepare
	M5GateReleasedBeforeVisible
	M6NaiveClusterLock
	M7SavepointNoDoom
	M8RefReadNotCounted
	M9MoveNotCrossGroup
	M10WeakSSI
	M11BumpNotAWrite
	M12SecondSession
	M13ModeNotLatched
	M14HintSnapshotBeforeGate
	M15LateGateWaits
	M16FailedGateCaught
	M17ReadOnlyBranchSkipsBump
)

// MutantNames describes the mutants for the report.
var MutantNames = map[int]string{
	M1NoLateCheck:               "no late check (a late branch takes the gate without the counter update)",
	M2SnapshotBeforeGate:        "snapshot before the gate on a fresh branch (SELECT before LOCK)",
	M3ReadOnlyNotGated:          "a read-only cross-group transaction is not gated",
	M4GateReleasedAtPrepare:     "the gate is released at PREPARE",
	M5GateReleasedBeforeVisible: "the gate is released before the commit is visible",
	M6NaiveClusterLock:          "one cluster lock taken at the second group, no counter check (the naive version)",
	M7SavepointNoDoom:           "a savepoint rollback does not doom the transaction",
	M8RefReadNotCounted:         "a reference table read is not counted as the local group",
	M9MoveNotCrossGroup:         "a move cut-over is not a cross-group transaction",
	M10WeakSSI:                  "the node's SSI is weakened: a dangerous structure is looked for only when its pivot commits (T_out committed before the pivot, and nothing else)",
	M11BumpNotAWrite:            "the counter bump is not a write (one-phase commit allowed for a cross-group transaction)",
	M12SecondSession:            "a second session of a node (a role switch) gets its own snapshot and gate holder",
	M13ModeNotLatched:           "the mode is read at each note, not latched",
	M14HintSnapshotBeforeGate:   "the hint takes the snapshot before the gate",
	M15LateGateWaits:            "a late gate waits instead of failing at once (a liveness difference)",
	M16FailedGateCaught:         "a failed gate caught in a savepoint does not doom the transaction",
	M17ReadOnlyBranchSkipsBump:  "a declared READ ONLY branch is allowed to skip the bump",
}

// world is the static part of an exploration.
type world struct {
	sc      *Scenario
	mutant  int
	crash   bool
	strict  bool // the counter rows count as data in the cycle check (the unmutated model is checked both ways)
	nT, nG  int
	nData   int
	keyNode [MaxK]int8 // the node of every key
	ctrKey  [MaxN]int  // counter key of a node
	refKey  [MaxN]int  // reference replica of a node
	nKeys   int
	// observations for the liveness verdict of mutant 15
	lateWaits       int
	lateWaitUseless int
}

func newWorld(sc *Scenario, mutant int, crash bool) *world {
	w := &world{sc: sc, mutant: mutant, crash: crash, nT: len(sc.Progs), nG: sc.G, nData: len(sc.KeyNode)}
	for i, n := range sc.KeyNode {
		w.keyNode[i] = int8(n)
	}
	k := w.nData
	for n := 0; n < w.nG; n++ {
		w.ctrKey[n] = k
		w.keyNode[k] = int8(n)
		k++
	}
	for n := 0; n < w.nG; n++ {
		w.refKey[n] = k
		w.keyNode[k] = int8(n)
		k++
	}
	w.nKeys = k
	return w
}

func (w *world) initial() state {
	var s state
	for n := range s.n {
		s.n[n].gate = -1
	}
	s.global = -1
	for i := range s.b {
		for k := range s.b[i].rf {
			s.b[i].rf[k] = -1
		}
	}
	return s
}

func bidx(t, n, sess int) int { return (t*MaxN+n)*2 + sess }
func bTxn(b int) int          { return b / (MaxN * 2) }
func bNode(b int) int         { return (b / 2) % MaxN }
func bSess(b int) int         { return b % 2 }
