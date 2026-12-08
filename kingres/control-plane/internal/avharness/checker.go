// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// Kinds of anomaly the checker reports. The first group are violations: with the protocol of the design built and
// switched on they must not occur (FRACTURED_READ), or they are errors of the database or of the harness at any time.
// The second group is information: not promised by the design (3.3), reported so that nobody mistakes it for a defect.
const (
	// KFractured is the anomaly of the phase: one read saw the rows of a distributed transaction at some of its groups
	// and not at others (anomaly A of the design, 3.3). The same shape for a retire transaction is a fracture of the delete.
	KFractured = "FRACTURED_READ"
	// KTornGroup: a read saw some but not all rows of a transaction at one group; one group is one PostgreSQL
	// instance, which is atomic by itself, so this is a bug below the protocol (or a lost row), not a visibility effect.
	KTornGroup = "TORN_GROUP_READ"
	// KAborted: a read saw a row of a transaction that certainly did not commit (G1a, aborted read).
	KAborted = "ABORTED_READ"
	// KUnknown: a read saw a transaction value, or a key of a transaction, that the history never wrote.
	KUnknown = "UNKNOWN_VALUE"
	// KFuture: a read that completed before a write was invoked saw it.
	KFuture = "FUTURE_READ"
	// KDuplicate: one read saw a key twice, or under two different transactions.
	KDuplicate = "DUPLICATE_VALUE"
	// KLost: after the workload stopped and the faults were healed, a transaction that committed is missing (all or
	// some of its rows) and was never deleted.
	KLost = "LOST_WRITE"
	// KPartialFinal: in the final state an indeterminate transaction has some of its rows and not all (a lost part: the
	// exception of the design, 0, "dtx_incident"; at any other time a bug of the commit protocol).
	KPartialFinal = "PARTIAL_FINAL_STATE"
	// KStale: a read that began after a write was acknowledged did not see it.
	KStale = "STALE_READ"
	// KRegressed: a read did not see a transaction that an earlier read (complete before this one began) had seen in full.
	KRegressed = "REGRESSED_READ"
	// KResurrected: a read that began after a retire was acknowledged saw rows of the deleted transaction.
	KResurrected = "RESURRECTED_ROWS"
	// KLostDelete: the final state still has rows of a transaction whose retire was acknowledged.
	KLostDelete = "LOST_DELETE"
	// KHarness: the history itself is malformed (a value reused); the run proves nothing.
	KHarness = "HARNESS_ERROR"

	// KCausal is information: a read saw a transaction B and not a transaction A that was acknowledged before B began,
	// while the read began before A was acknowledged. Causal order across groups is not promised (design 3.3, anomaly B).
	KCausal = "CAUSAL_INVERSION"
	// KInDoubt is information: a read saw a transaction whose write is indeterminate (fine, counted).
	KInDoubt = "INDETERMINATE_WRITE_SEEN"
)

// Options of the checker.
type Options struct {
	// StaleAsInfo reports STALE_READ and REGRESSED_READ as information instead of violations (a run in which reads go
	// to standbys, or a failover to an asynchronous standby, may lose or delay acknowledged commits).
	StaleAsInfo bool
	// MaxExamples caps the examples kept per kind (the counts are exact). Default 20.
	MaxExamples int
}

// Anomaly is one finding.
type Anomaly struct {
	Kind      string `json:"kind"`
	Violation bool   `json:"violation"`
	Read      int64  `json:"read,omitempty"` // index of the invoke event of the read
	Tx        int64  `json:"tx,omitempty"`
	Detail    string `json:"detail"`
}

// Stats counts what the history held.
type Stats struct {
	Writes, WritesOK, WritesFail, WritesInfo int
	Retires, RetiresOK                       int
	Reads, ReadsOK, ReadsFail                int
	FinalReads                               int
	NemesisEvents                            int
	// ReadsWithFracture is the number of ok reads with at least one fractured transaction; FracturedTxs the number of
	// distinct transactions seen fractured by some read; FractureRate is ReadsWithFracture / ReadsOK.
	ReadsWithFracture int
	FracturedTxs      int
	FractureRate      float64
	// MultiGroupWritesOK is the number of acknowledged writes that touched two or more groups (the ones that can fracture).
	MultiGroupWritesOK int
}

// Report is the result of a check.
type Report struct {
	Violations []Anomaly      `json:"violations"`
	Infos      []Anomaly      `json:"infos"`
	Counts     map[string]int `json:"counts"` // exact number per kind, also of the findings not kept as examples
	Stats      Stats          `json:"stats"`
}

// Valid is true when there is no violation.
func (r *Report) Valid() bool { return len(r.Violations) == 0 }

// Count is the number of findings of the kind.
func (r *Report) Count(kind string) int { return r.Counts[kind] }

// String is a short human summary.
func (r *Report) String() string {
	var sb strings.Builder
	s := r.Stats
	fmt.Fprintf(&sb, "writes %d (ok %d, fail %d, indeterminate %d; %d ok writes touched several groups), retires %d (ok %d), reads %d (ok %d, failed %d), final reads %d, nemesis events %d\n",
		s.Writes, s.WritesOK, s.WritesFail, s.WritesInfo, s.MultiGroupWritesOK, s.Retires, s.RetiresOK, s.Reads, s.ReadsOK, s.ReadsFail, s.FinalReads, s.NemesisEvents)
	fmt.Fprintf(&sb, "fractured reads: %d of %d ok reads (rate %.4f), %d distinct transactions\n", s.ReadsWithFracture, s.ReadsOK, s.FractureRate, s.FracturedTxs)
	kinds := make([]string, 0, len(r.Counts))
	for k := range r.Counts {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		fmt.Fprintf(&sb, "  %-26s %d\n", k, r.Counts[k])
	}
	if r.Valid() {
		sb.WriteString("RESULT: no violation\n")
	} else {
		sb.WriteString("RESULT: VIOLATIONS\n")
		shown := map[string]int{}
		for _, a := range r.Violations {
			if shown[a.Kind] >= 3 {
				continue
			}
			shown[a.Kind]++
			fmt.Fprintf(&sb, "  e.g. %s: %s\n", a.Kind, a.Detail)
		}
	}
	return sb.String()
}

// op is an invoke event with its completion.
type op struct {
	f       string
	process int
	tx      int64
	inv     Event
	comp    *Event
	outcome string
	planned map[int64]int // key -> group (write, retire)
	perGrp  map[int]int   // planned rows per group
}

func (o *op) invIdx() int64 { return o.inv.Index }
func (o *op) compIdx() int64 {
	if o.comp == nil {
		return math.MaxInt64
	}
	return o.comp.Index
}

func newOp(e Event) *op {
	o := &op{f: e.F, process: e.Process, tx: e.Tx, inv: e, outcome: Info}
	if len(e.Rows) > 0 {
		o.planned = make(map[int64]int, len(e.Rows))
		o.perGrp = map[int]int{}
		for _, r := range e.Rows {
			o.planned[r.K] = r.G
			o.perGrp[r.G]++
		}
	}
	return o
}

type checker struct {
	opt    Options
	rep    *Report
	writes map[int64]*op
	retire map[int64]*op // by the transaction deleted
	reads  []*op
	finals []*op
	// lowest completion index of a read that saw the transaction in full
	fullSeenAt map[int64]int64
	fracTxs    map[int64]bool
	sortedTx   []int64 // transaction values of all writes, ascending
}

func (c *checker) add(kind string, violation bool, read int64, tx int64, format string, args ...any) {
	c.rep.Counts[kind]++
	max := c.opt.MaxExamples
	if max <= 0 {
		max = 20
	}
	a := Anomaly{Kind: kind, Violation: violation, Read: read, Tx: tx, Detail: fmt.Sprintf(format, args...)}
	list := &c.rep.Infos
	if violation {
		list = &c.rep.Violations
	}
	n := 0
	for _, x := range *list {
		if x.Kind == kind {
			n++
		}
	}
	if n < max {
		*list = append(*list, a)
	}
}

// Check examines a history. What it checks, exactly (README.md has the same list with the reasons):
//
//   - FRACTURED_READ and TORN_GROUP_READ: per read, per transaction seen, are all its planned rows seen, at every group.
//   - ABORTED_READ, UNKNOWN_VALUE, FUTURE_READ, DUPLICATE_VALUE: the classic checks on what a read may contain.
//   - STALE_READ, REGRESSED_READ, RESURRECTED_ROWS: acknowledged effects (writes and retires) are visible to reads that
//     begin after the acknowledgement; once seen in full they stay seen.
//   - LOST_WRITE, PARTIAL_FINAL_STATE, LOST_DELETE: the final read, after the faults are healed and recovery had time.
//   - CAUSAL_INVERSION and INDETERMINATE_WRITE_SEEN as information only.
//
// Not checked: serializability, snapshot isolation, write skew, phantoms, the order of two transactions that
// overlap in time, the effects of indeterminate writes beyond their atomicity in the final state.
func Check(events []Event, opt Options) *Report {
	c := &checker{opt: opt, rep: &Report{Counts: map[string]int{}}, writes: map[int64]*op{}, retire: map[int64]*op{},
		fullSeenAt: map[int64]int64{}, fracTxs: map[int64]bool{}}
	c.pair(events)
	c.stats()
	for _, r := range c.reads {
		if r.outcome == OK {
			c.checkRead(r, false)
		}
	}
	for _, r := range c.finals {
		if r.outcome == OK {
			c.checkRead(r, true)
		}
	}
	c.regressions()
	c.final()
	c.rep.Stats.FracturedTxs = len(c.fracTxs)
	if c.rep.Stats.ReadsOK > 0 {
		c.rep.Stats.FractureRate = float64(c.rep.Stats.ReadsWithFracture) / float64(c.rep.Stats.ReadsOK)
	}
	return c.rep
}

// pair matches every invoke with its completion on the same process.
func (c *checker) pair(events []Event) {
	pending := map[int]*op{}
	var all []*op
	for _, e := range events {
		switch e.Type {
		case NemesisEvent:
			c.rep.Stats.NemesisEvents++
		case Invoke:
			if p := pending[e.Process]; p != nil { // the client began again without a completion: the old one is indeterminate
				p.outcome = Info
			}
			o := newOp(e)
			pending[e.Process] = o
			all = append(all, o)
		case OK, Fail, Info:
			o := pending[e.Process]
			if o == nil {
				continue
			}
			ev := e
			o.comp, o.outcome = &ev, e.Type
			delete(pending, e.Process)
		}
	}
	for _, o := range all {
		switch o.f {
		case FWrite:
			if prev, dup := c.writes[o.tx]; dup {
				c.add(KHarness, true, o.invIdx(), o.tx, "transaction value %d written twice (events %d and %d): the values must be unique", o.tx, prev.invIdx(), o.invIdx())
				continue
			}
			c.writes[o.tx] = o
			c.sortedTx = append(c.sortedTx, o.tx)
		case FRetire:
			c.retire[o.tx] = o
		case FRead:
			c.reads = append(c.reads, o)
		case FFinalRead:
			c.finals = append(c.finals, o)
		}
	}
	sort.Slice(c.sortedTx, func(i, j int) bool { return c.sortedTx[i] < c.sortedTx[j] })
	// a key written by two different transactions makes every conclusion unsafe
	owner := map[int64]int64{}
	for _, tx := range c.sortedTx {
		for k := range c.writes[tx].planned {
			if o, dup := owner[k]; dup {
				c.add(KHarness, true, c.writes[tx].invIdx(), tx, "key %d planned by transactions %d and %d", k, o, tx)
			}
			owner[k] = tx
		}
	}
}

func (c *checker) stats() {
	s := &c.rep.Stats
	for _, o := range c.writes {
		s.Writes++
		switch o.outcome {
		case OK:
			s.WritesOK++
			if len(o.perGrp) > 1 {
				s.MultiGroupWritesOK++
			}
		case Fail:
			s.WritesFail++
		default:
			s.WritesInfo++
		}
	}
	for _, o := range c.retire {
		s.Retires++
		if o.outcome == OK {
			s.RetiresOK++
		}
	}
	for _, o := range c.reads {
		s.Reads++
		if o.outcome == OK {
			s.ReadsOK++
		} else {
			s.ReadsFail++
		}
	}
	s.FinalReads = len(c.finals)
}

// inScope says whether the read's statement covers the transaction.
func inScope(r *op, tx int64) bool {
	if len(r.inv.Txs) > 0 {
		for _, t := range r.inv.Txs {
			if t == tx {
				return true
			}
		}
		return false
	}
	return tx >= r.inv.Lo
}

// scopeTxs lists the transactions of the history that the read covers.
func (c *checker) scopeTxs(r *op) []int64 {
	if len(r.inv.Txs) > 0 {
		var out []int64
		for _, t := range r.inv.Txs {
			if c.writes[t] != nil {
				out = append(out, t)
			}
		}
		return out
	}
	i := sort.Search(len(c.sortedTx), func(i int) bool { return c.sortedTx[i] >= r.inv.Lo })
	return c.sortedTx[i:]
}

// retiredMaybe reports whether a retire of tx may already have taken effect (or be taking effect) when the read ends.
func (c *checker) retiredMaybe(tx int64, readCompleteIdx int64) bool {
	rt := c.retire[tx]
	return rt != nil && rt.invIdx() < readCompleteIdx && rt.outcome != Fail
}

func (c *checker) checkRead(r *op, final bool) {
	if r.comp == nil {
		return
	}
	seen := map[int64][]int64{}
	for _, s := range r.comp.Seen {
		seen[s.Tx] = append(seen[s.Tx], s.Keys...)
	}
	seenKeyOwner := map[int64]int64{}
	fractured := false
	var maxSeenInv int64 = -1
	var maxSeenTx int64
	for tx, keys := range seen {
		w := c.writes[tx]
		if w == nil {
			c.add(KUnknown, true, r.invIdx(), tx, "read %d saw transaction %d, which the history never wrote (keys %v)", r.invIdx(), tx, head(keys))
			continue
		}
		if !final && !inScope(r, tx) {
			continue // a statement shape that returned more than it covers is not judged on the extra
		}
		switch w.outcome {
		case Fail:
			c.add(KAborted, true, r.invIdx(), tx, "read %d saw transaction %d, which was rolled back (write event %d)", r.invIdx(), tx, w.invIdx())
		case Info:
			c.add(KInDoubt, false, r.invIdx(), tx, "read %d saw transaction %d, whose write is indeterminate", r.invIdx(), tx)
		}
		if w.invIdx() > r.compIdx() {
			c.add(KFuture, true, r.invIdx(), tx, "read %d completed before the write of transaction %d was invoked (event %d)", r.invIdx(), tx, w.invIdx())
		}
		if rt := c.retire[tx]; !final && rt != nil && rt.outcome == OK && rt.compIdx() < r.invIdx() {
			c.add(KResurrected, true, r.invIdx(), tx, "read %d began after the retire of transaction %d was acknowledged (event %d) and saw %d of its rows", r.invIdx(), tx, rt.compIdx(), len(keys))
		}
		vis := map[int64]bool{}
		for _, k := range keys {
			if _, ok := w.planned[k]; !ok {
				c.add(KUnknown, true, r.invIdx(), tx, "read %d saw key %d under transaction %d, which did not plan it", r.invIdx(), k, tx)
				continue
			}
			if o, dup := seenKeyOwner[k]; dup && o != tx {
				c.add(KDuplicate, true, r.invIdx(), tx, "read %d saw key %d under transactions %d and %d", r.invIdx(), k, o, tx)
			}
			seenKeyOwner[k] = tx
			if vis[k] {
				c.add(KDuplicate, true, r.invIdx(), tx, "read %d saw key %d of transaction %d twice", r.invIdx(), k, tx)
			}
			vis[k] = true
		}
		n := len(w.planned)
		if !final && len(vis) == n {
			if m, ok := c.fullSeenAt[tx]; !ok || r.compIdx() < m {
				c.fullSeenAt[tx] = r.compIdx()
			}
		}
		if len(vis) > 0 && len(vis) < n && !final {
			c.fracture(r, w, vis, &fractured, c.retiredMaybe(tx, r.compIdx()))
		}
		if len(vis) > 0 && w.invIdx() > maxSeenInv {
			maxSeenInv, maxSeenTx = w.invIdx(), tx
		}
	}
	if final {
		return // the final read is judged by final()
	}
	if fractured {
		c.rep.Stats.ReadsWithFracture++
	}
	// What the read did not see: acknowledged writes it should have seen, and the causal information.
	for _, tx := range c.scopeTxs(r) {
		w := c.writes[tx]
		if w.outcome != OK {
			continue
		}
		if _, ok := seen[tx]; ok {
			continue
		}
		if c.retiredMaybe(tx, r.compIdx()) {
			continue
		}
		switch {
		case w.compIdx() < r.invIdx():
			c.add(KStale, !c.opt.StaleAsInfo, r.invIdx(), tx, "read %d began after the write of transaction %d was acknowledged (event %d) and saw none of its rows", r.invIdx(), tx, w.compIdx())
		case maxSeenInv > w.compIdx():
			c.add(KCausal, false, r.invIdx(), tx, "read %d saw transaction %d (invoked at event %d) but not transaction %d, which was acknowledged (event %d) before that began and after the read began", r.invIdx(), maxSeenTx, maxSeenInv, tx, w.compIdx())
		}
	}
}

// fracture reports one transaction seen in part.
func (c *checker) fracture(r *op, w *op, vis map[int64]bool, fractured *bool, retire bool) {
	visPer := map[int]int{}
	for k := range vis {
		visPer[w.planned[k]]++
	}
	var full, missing, partial []int
	for g, n := range w.perGrp {
		switch v := visPer[g]; {
		case v == 0:
			missing = append(missing, g)
		case v < n:
			partial = append(partial, g)
		default:
			full = append(full, g)
		}
	}
	sort.Ints(full)
	sort.Ints(missing)
	sort.Ints(partial)
	what := "write"
	if retire {
		what = "write or its retire"
	}
	if len(partial) > 0 {
		c.add(KTornGroup, true, r.invIdx(), w.tx, "read %d saw only some rows of transaction %d at group(s) %v (%s)", r.invIdx(), w.tx, partial, what)
	}
	if len(missing) > 0 && len(full)+len(partial) > 0 {
		c.add(KFractured, true, r.invIdx(), w.tx, "read %d saw transaction %d (%s, %d groups) at group(s) %v and not at group(s) %v", r.invIdx(), w.tx, what, len(w.perGrp), append(append([]int{}, full...), partial...), missing)
		*fractured = true
		c.fracTxs[w.tx] = true
	}
}

// regressions reports a read that did not see a transaction that an earlier read had seen in full.
func (c *checker) regressions() {
	if len(c.fullSeenAt) == 0 {
		return
	}
	txs := make([]int64, 0, len(c.fullSeenAt))
	for tx := range c.fullSeenAt {
		txs = append(txs, tx)
	}
	sort.Slice(txs, func(i, j int) bool { return txs[i] < txs[j] })
	for _, r := range c.reads {
		if r.outcome != OK || r.comp == nil {
			continue
		}
		seen := map[int64]bool{}
		for _, s := range r.comp.Seen {
			seen[s.Tx] = true
		}
		for _, tx := range txs {
			if !inScope(r, tx) || seen[tx] || c.retiredMaybe(tx, r.compIdx()) {
				continue
			}
			if w := c.writes[tx]; w != nil && w.outcome == OK && w.compIdx() < r.invIdx() {
				continue // already a STALE_READ
			}
			if at := c.fullSeenAt[tx]; at < r.invIdx() {
				c.add(KRegressed, !c.opt.StaleAsInfo, r.invIdx(), tx, "read %d did not see transaction %d, which a read that completed at event %d had seen in full", r.invIdx(), tx, at)
			}
		}
	}
}

// final judges the last final read that returned ok.
func (c *checker) final() {
	var fr *op
	for _, r := range c.finals {
		if r.outcome == OK {
			fr = r
		}
	}
	if fr == nil {
		return
	}
	seen := map[int64]map[int64]bool{}
	for _, s := range fr.comp.Seen {
		m := seen[s.Tx]
		if m == nil {
			m = map[int64]bool{}
			seen[s.Tx] = m
		}
		for _, k := range s.Keys {
			m[k] = true
		}
	}
	for _, tx := range c.sortedTx {
		w := c.writes[tx]
		rt := c.retire[tx]
		vis := 0
		for k := range seen[tx] {
			if _, ok := w.planned[k]; ok {
				vis++
			}
		}
		n := len(w.planned)
		switch {
		case rt != nil && rt.outcome == OK:
			if vis > 0 {
				c.add(KLostDelete, true, fr.invIdx(), tx, "the final state still has %d of %d rows of transaction %d, whose retire was acknowledged (event %d)", vis, n, tx, rt.compIdx())
			}
		case rt != nil && rt.outcome == Info:
			if vis > 0 && vis < n {
				c.add(KPartialFinal, true, fr.invIdx(), tx, "final state: transaction %d has %d of %d rows and an indeterminate retire", tx, vis, n)
			}
		case w.outcome == OK:
			if vis < n {
				c.add(KLost, true, fr.invIdx(), tx, "final state: acknowledged transaction %d (event %d) has %d of %d rows", tx, w.compIdx(), vis, n)
			}
		case w.outcome == Info:
			if vis > 0 && vis < n {
				c.add(KPartialFinal, true, fr.invIdx(), tx, "final state: indeterminate transaction %d has %d of %d rows (a lost part)", tx, vis, n)
			}
		}
	}
}

func head(k []int64) []int64 {
	if len(k) > 5 {
		return k[:5]
	}
	return k
}
