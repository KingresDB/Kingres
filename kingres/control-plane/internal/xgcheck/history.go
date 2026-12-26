// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Table names the data type of a micro-operation.
type Table int

const (
	// TList is the list-append table: a list per key, append and read of the whole list. Values are unique, so a read fixes the order of the appends it saw.
	TList Table = iota
	// TReg is the register table: read and write of a single value per key. Every write also reports the value it replaced (read in the same
	// statement), which fixes the version chain of the key.
	TReg
	// TPred is the predicate table: rows (k, v) with unique v, inserted one by one and counted or listed over a range of k.
	TPred
)

func (t Table) String() string {
	switch t {
	case TList:
		return "list"
	case TReg:
		return "reg"
	case TPred:
		return "pred"
	}
	return "?"
}

// OpKind is the kind of a micro-operation.
type OpKind int

const (
	OpAppend OpKind = iota // append Val to the list of Key
	OpRead                 // read the list of Key (Seen), or the register of Key (Val is the value read)
	OpWrite                // write Val to the register of Key; Prev is the value the write replaced
	OpInsert               // insert the row (Key, Val)
	OpScan                 // read the rows of the range [Lo, Hi] (Seen holds their Val)
)

// MicroOp is one operation of a transaction with what it observed.
type MicroOp struct {
	Table Table
	Kind  OpKind
	Key   int
	Val   int64
	Prev  int64
	Seen  []int64
	Lo    int
	Hi    int
}

// Status is what the checker knows of the end of a transaction.
type Status int

const (
	// Committed: the client got the commit.
	Committed Status = iota
	// Aborted: an error ended the transaction before or at its commit, and the error says it did not commit (a serialization failure, a deadlock, a refusal).
	Aborted
	// Indeterminate: the outcome at the commit is not known (a timeout, a lost connection). The checker resolves it from the final state.
	Indeterminate
)

func (s Status) String() string {
	switch s {
	case Committed:
		return "committed"
	case Aborted:
		return "aborted"
	}
	return "indeterminate"
}

// Txn is one transaction of the history.
type Txn struct {
	ID      int
	Process int
	Origin  int // node index the session ran on
	Start   time.Time
	End     time.Time
	Status  Status
	Err     string // SQLSTATE and message of the error that ended it, if any
	Ops     []MicroOp
	// Groups is the set of shard groups the operations of this transaction touched: more than one means a cross-group transaction.
	Groups []int
	// Hinted is true when the transaction began with SET LOCAL kingres_shard.cross_group = on (the fresh path); false is the late path.
	Hinted bool
}

// Cross reports whether the transaction worked on more than one group.
func (t *Txn) Cross() bool { return len(t.Groups) > 1 }

// History is everything the checker needs: the transactions and the final state read after the run was quiet.
type History struct {
	Txns []*Txn
	// FinalList is the final list of every list key; FinalReg the final value of every register key; FinalPred the final rows (k, v) as v by k.
	FinalList map[int][]int64
	FinalReg  map[int]int64
	FinalPred map[int][]int64
	// GroupOf gives the shard group of a key of a table (for the report only).
	GroupOf func(Table, int) int `json:"-"`
}

// Name is the text of a transaction in a report.
func (h *History) Name(i int) string {
	t := h.Txns[i]
	gs := make([]string, len(t.Groups))
	for j, g := range t.Groups {
		gs[j] = fmt.Sprint(g)
	}
	return fmt.Sprintf("T%d(node %d, groups {%s}, %s)", t.ID, t.Origin, strings.Join(gs, ","), opsSummary(t))
}

func opsSummary(t *Txn) string {
	var parts []string
	for _, o := range t.Ops {
		switch {
		case o.Table == TList && o.Kind == OpAppend:
			parts = append(parts, fmt.Sprintf("append(l%d,%d)", o.Key, o.Val))
		case o.Table == TList && o.Kind == OpRead:
			parts = append(parts, fmt.Sprintf("read(l%d)=%s", o.Key, shortList(o.Seen)))
		case o.Table == TReg && o.Kind == OpWrite:
			parts = append(parts, fmt.Sprintf("write(r%d,%d<-%d)", o.Key, o.Val, o.Prev))
		case o.Table == TReg && o.Kind == OpRead:
			parts = append(parts, fmt.Sprintf("read(r%d)=%d", o.Key, o.Val))
		case o.Table == TPred && o.Kind == OpInsert:
			parts = append(parts, fmt.Sprintf("insert(p%d,%d)", o.Key, o.Val))
		case o.Table == TPred && o.Kind == OpScan:
			parts = append(parts, fmt.Sprintf("scan(p[%d..%d])=%s", o.Lo, o.Hi, shortList(o.Seen)))
		}
	}
	return strings.Join(parts, " ")
}

// Finding is a violation that is not a cycle: an element that no committed transaction wrote, a lost write, an incompatible read.
type Finding struct {
	Class string
	Text  string
}

func (f Finding) String() string { return f.Class + ": " + f.Text }

// Result is what Check returns.
type Result struct {
	Committed, Aborted, Indeterminate, ResolvedCommitted, Unresolved int
	CommittedCross, CommittedSingle                                  int
	Cycles                                                           []Cycle
	CycleText                                                        []string
	Findings                                                         []Finding
}

// Clean reports whether nothing was found.
func (r *Result) Clean() bool { return len(r.Cycles) == 0 && len(r.Findings) == 0 }

// CycleCounts counts the cycles per class.
func (r *Result) CycleCounts() map[Class]int {
	m := map[Class]int{}
	for _, c := range r.Cycles {
		m[c.Class]++
	}
	return m
}

// Summary is one block of text.
func (r *Result) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "transactions: committed %d (cross-group %d, single-group %d), aborted %d, indeterminate %d (resolved committed %d, unresolved %d)\n",
		r.Committed, r.CommittedCross, r.CommittedSingle, r.Aborted, r.Indeterminate, r.ResolvedCommitted, r.Unresolved)
	counts := r.CycleCounts()
	var keys []string
	for c := range counts {
		keys = append(keys, string(c))
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		b.WriteString("cycles: none\n")
	}
	for _, k := range keys {
		fmt.Fprintf(&b, "cycles: %s x %d (strongly connected components that hold one)\n", k, counts[Class(k)])
	}
	fmt.Fprintf(&b, "other findings: %d\n", len(r.Findings))
	return b.String()
}

// shortList renders a list for a report: the length and the last three elements (the reads of a long run are thousands of elements).
func shortList(l []int64) string {
	if len(l) <= 4 {
		return fmt.Sprint(l)
	}
	return fmt.Sprintf("[%d elements, ..., %v]", len(l), l[len(l)-3:])
}
