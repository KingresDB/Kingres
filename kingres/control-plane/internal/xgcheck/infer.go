// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import (
	"fmt"
	"sort"
)

// maxFindings bounds the findings kept per class so that one broken run does not print a million lines.
const maxFindings = 40

type checker struct {
	h       *History
	res     *Result
	status  []Status // resolved status of every transaction
	vertex  []int    // transaction index -> vertex in the graph, -1 if not committed
	back    []int    // vertex -> transaction index
	g       *Graph
	counts  map[string]int
	listW   map[int]map[int64]int // list key -> element -> writer transaction index
	predW   map[int64]int         // pred value -> writer index
	predK   map[int64]int         // pred value -> key
	regW    map[int]map[int64]int // register key -> value -> writer index
	regNext map[int]map[int64][]int
}

func (c *checker) find(class, format string, args ...any) {
	c.counts[class]++
	if c.counts[class] > maxFindings {
		return
	}
	c.res.Findings = append(c.res.Findings, Finding{Class: class, Text: fmt.Sprintf(format, args...)})
}

// Check infers the dependency graph of a history and returns every cycle and every other violation it finds.
func Check(h *History) *Result {
	c := &checker{h: h, res: &Result{}, counts: map[string]int{}}
	c.index()
	c.resolve()
	c.buildVertices()
	c.inferList()
	c.inferReg()
	c.inferPred()
	for _, cyc := range c.g.FindCycles() {
		// translate the vertices back to transaction indexes for the report
		cyc.Edges = c.g.collapse(cyc.Edges)
		edges := make([]Edge, len(cyc.Edges))
		for i, e := range cyc.Edges {
			edges[i] = Edge{From: c.back[e.From], To: c.back[e.To], Kind: e.Kind, Why: e.Text()}
		}
		cyc.Edges = edges
		c.res.Cycles = append(c.res.Cycles, cyc)
		c.res.CycleText = append(c.res.CycleText, cyc.Describe(h.Name))
	}
	return c.res
}

// index builds the maps of writers over every transaction, whatever its status: a read can see the element of a transaction that the client
// believes aborted, and that is what the checker has to be able to say.
func (c *checker) index() {
	c.listW = map[int]map[int64]int{}
	c.predW = map[int64]int{}
	c.predK = map[int64]int{}
	c.regW = map[int]map[int64]int{}
	for i, t := range c.h.Txns {
		for _, o := range t.Ops {
			switch {
			case o.Table == TList && o.Kind == OpAppend:
				m := c.listW[o.Key]
				if m == nil {
					m = map[int64]int{}
					c.listW[o.Key] = m
				}
				m[o.Val] = i
			case o.Table == TReg && o.Kind == OpWrite:
				m := c.regW[o.Key]
				if m == nil {
					m = map[int64]int{}
					c.regW[o.Key] = m
				}
				m[o.Val] = i
			case o.Table == TPred && o.Kind == OpInsert:
				c.predW[o.Val] = i
				c.predK[o.Val] = o.Key
			}
		}
	}
}

func hasWrites(t *Txn) bool {
	for _, o := range t.Ops {
		if o.Kind == OpAppend || o.Kind == OpWrite || o.Kind == OpInsert {
			return true
		}
	}
	return false
}

// present reports whether the effect of one write of t can be seen in the final state.
func (c *checker) present(o MicroOp) bool {
	switch {
	case o.Table == TList:
		for _, v := range c.h.FinalList[o.Key] {
			if v == o.Val {
				return true
			}
		}
	case o.Table == TReg:
		if c.h.FinalReg[o.Key] == o.Val {
			return true
		}
		// it was replaced: another write names it as the value it replaced
		for _, t := range c.h.Txns {
			if t.Status == Aborted {
				continue
			}
			for _, w := range t.Ops {
				if w.Table == TReg && w.Kind == OpWrite && w.Key == o.Key && w.Prev == o.Val {
					return true
				}
			}
		}
	case o.Table == TPred:
		for _, v := range c.h.FinalPred[o.Key] {
			if v == o.Val {
				return true
			}
		}
	}
	return false
}

// resolve decides every indeterminate transaction from the final state: one whose writes are present committed; one whose writes are absent
// aborted; one that is half present broke atomicity (a finding) and counts as committed.
func (c *checker) resolve() {
	c.status = make([]Status, len(c.h.Txns))
	for i, t := range c.h.Txns {
		c.status[i] = t.Status
		switch t.Status {
		case Committed:
			c.res.Committed++
		case Aborted:
			c.res.Aborted++
		case Indeterminate:
			c.res.Indeterminate++
			if !hasWrites(t) {
				// a reader that does not know its end: it changed nothing, and its reads are kept in the graph (it is treated as committed, the safe side: a
				// cycle through it can be a false alarm when it in fact aborted, never a hidden one)
				c.status[i] = Committed
				c.res.Unresolved++
				continue
			}
			pres, abs := 0, 0
			for _, o := range t.Ops {
				if o.Kind != OpAppend && o.Kind != OpWrite && o.Kind != OpInsert {
					continue
				}
				if c.present(o) {
					pres++
				} else {
					abs++
				}
			}
			switch {
			case pres > 0 && abs == 0:
				c.status[i] = Committed
				c.res.ResolvedCommitted++
			case pres == 0:
				c.status[i] = Aborted
			default:
				c.status[i] = Committed
				c.res.ResolvedCommitted++
				c.find("atomicity", "%s: %d of its writes are in the final state and %d are not (an indeterminate transaction applied half)", c.h.Name(i), pres, abs)
			}
		}
	}
}

func (c *checker) buildVertices() {
	c.vertex = make([]int, len(c.h.Txns))
	for i, t := range c.h.Txns {
		c.vertex[i] = -1
		if c.status[i] != Committed {
			continue
		}
		c.vertex[i] = len(c.back)
		c.back = append(c.back, i)
		if t.Cross() {
			c.res.CommittedCross++
		} else {
			c.res.CommittedSingle++
		}
	}
	c.g = NewGraph(len(c.back))
}

func (c *checker) edge(fromTxn, toTxn int, k EdgeKind, why func() string) {
	if fromTxn < 0 || toTxn < 0 || fromTxn == toTxn {
		return
	}
	u, v := c.vertex[fromTxn], c.vertex[toTxn]
	if u < 0 || v < 0 {
		return
	}
	c.g.Add(u, v, k, why)
}

func (c *checker) committed(i int) bool { return c.status[i] == Committed }

// writerOf returns the writer of an element, with the checks that every element read or listed has a writer that did not abort.
func (c *checker) writerOfList(key int, v int64, ctx func() string) (int, bool) {
	w, ok := c.listW[key][v]
	if !ok {
		c.find("garbage", "%s: element %d of list %d was appended by no transaction", ctx(), v, key)
		return -1, false
	}
	if c.status[w] == Aborted {
		c.find("G1a", "%s: element %d of list %d was appended by %s, which aborted", ctx(), v, key, c.h.Name(w))
		return -1, false
	}
	return w, true
}

func (c *checker) inferList() {
	h := c.h
	keys := make([]int, 0, len(h.FinalList))
	for k := range h.FinalList {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	pos := map[int]map[int64]int{}
	for _, k := range keys {
		final := h.FinalList[k]
		pos[k] = map[int64]int{}
		for i, v := range final {
			if _, dup := pos[k][v]; dup {
				c.find("duplicate", "element %d appears twice in the final list %d", v, k)
			}
			pos[k][v] = i
		}
		// ww along the final order
		var prev = -1
		for i, v := range final {
			w, ok := c.writerOfList(k, v, func() string { return fmt.Sprintf("final list %d", k) })
			if !ok {
				prev = -1
				continue
			}
			if prev >= 0 {
				c.edge(prev, w, WW, func() string { return fmt.Sprintf("list %d: %d then %d", k, final[i-1], v) })
			}
			prev = w
		}
	}
	// a committed append must be in the final list
	for i, t := range h.Txns {
		if !c.committed(i) {
			continue
		}
		for _, o := range t.Ops {
			if o.Table == TList && o.Kind == OpAppend {
				if _, ok := pos[o.Key][o.Val]; !ok {
					c.find("lost-write", "%s: its append %d to list %d is not in the final list", h.Name(i), o.Val, o.Key)
				}
			}
		}
	}
	// reads
	for i, t := range h.Txns {
		if !c.committed(i) {
			continue
		}
		own := map[int]map[int64]bool{}
		lastView := map[int][]int64{}
		for _, o := range t.Ops {
			if o.Table != TList {
				continue
			}
			switch o.Kind {
			case OpAppend:
				if own[o.Key] == nil {
					own[o.Key] = map[int64]bool{}
				}
				own[o.Key][o.Val] = true
			case OpRead:
				view := o.Seen
				for len(view) > 0 && own[o.Key][view[len(view)-1]] {
					view = view[:len(view)-1]
				}
				if lv, ok := lastView[o.Key]; ok && !equalInts(lv, view) {
					c.find("non-repeatable", "%s: read list %d twice and saw %s then %s (own appends removed)", h.Name(i), o.Key, shortList(lv), shortList(view))
				}
				lastView[o.Key] = view
				final := h.FinalList[o.Key]
				okPrefix := len(view) <= len(final)
				for j := 0; okPrefix && j < len(view); j++ {
					okPrefix = view[j] == final[j]
				}
				if !okPrefix {
					c.find("incompatible-order", "%s: read list %d = %s, which is not a prefix of the final list %s", h.Name(i), o.Key, shortList(o.Seen), shortList(final))
					// still use the elements it saw for G1a
					for _, v := range view {
						c.writerOfList(o.Key, v, func() string { return h.Name(i) })
					}
					continue
				}
				m := len(view)
				if m > 0 {
					w, ok := c.writerOfList(o.Key, view[m-1], func() string { return h.Name(i) })
					if ok {
						c.edge(w, i, WR, func() string { return fmt.Sprintf("list %d: %s read up to %d", o.Key, "T", view[m-1]) })
						if m < len(final) && w != i {
							if w2, ok2 := c.listW[o.Key][final[m]]; ok2 && w2 == w {
								c.find("G1b", "%s: read list %d = %s, which stops inside %s's appends (next element %d is its too)", h.Name(i), o.Key, shortList(o.Seen), h.Name(w), final[m])
							}
						}
					}
					for _, v := range view[:m-1] { // the earlier elements only for G1a and garbage
						c.writerOfList(o.Key, v, func() string { return h.Name(i) })
					}
				}
				if m < len(final) {
					if w2, ok := c.listW[o.Key][final[m]]; ok && c.committed(w2) {
						c.edge(i, w2, RW, func() string {
							return fmt.Sprintf("list %d: read %d element(s), the next one %d was appended after", o.Key, m, final[m])
						})
					}
				}
			}
		}
	}
}

func equalInts(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (c *checker) inferReg() {
	h := c.h
	// the version chain of every key: the committed writes by the value they replaced
	c.regNext = map[int]map[int64][]int{}
	for i, t := range h.Txns {
		if !c.committed(i) {
			continue
		}
		for _, o := range t.Ops {
			if o.Table != TReg || o.Kind != OpWrite {
				continue
			}
			m := c.regNext[o.Key]
			if m == nil {
				m = map[int64][]int{}
				c.regNext[o.Key] = m
			}
			m[o.Prev] = append(m[o.Prev], i)
		}
	}
	for k, m := range c.regNext {
		for prev, ws := range m {
			if len(ws) > 1 {
				c.find("lost-update", "register %d: %d committed writes replaced the same value %d (a fork of the version chain: %s and %s)", k, len(ws), prev, h.Name(ws[0]), h.Name(ws[1]))
			}
			for _, w := range ws {
				if prev != 0 {
					if pw, ok := c.regW[k][prev]; ok {
						if c.status[pw] == Aborted {
							c.find("G1a", "register %d: %s replaced value %d, written by %s, which aborted", k, h.Name(w), prev, h.Name(pw))
						} else {
							c.edge(pw, w, WW, func() string { return fmt.Sprintf("register %d: %d replaced %d", k, c.valOf(w, k), prev) })
						}
					} else {
						c.find("garbage", "register %d: %s replaced value %d that no transaction wrote", k, h.Name(w), prev)
					}
				}
			}
		}
	}
	for i, t := range h.Txns {
		if !c.committed(i) {
			continue
		}
		own := map[int]bool{}
		for _, o := range t.Ops {
			if o.Table != TReg {
				continue
			}
			if o.Kind == OpWrite {
				own[o.Key] = true
				continue
			}
			if own[o.Key] {
				continue // a read of its own write says nothing
			}
			v := o.Val
			if v != 0 {
				pw, ok := c.regW[o.Key][v]
				switch {
				case !ok:
					c.find("garbage", "%s: read value %d of register %d that no transaction wrote", h.Name(i), v, o.Key)
				case c.status[pw] == Aborted:
					c.find("G1a", "%s: read value %d of register %d, written by %s, which aborted", h.Name(i), v, o.Key, h.Name(pw))
				default:
					c.edge(pw, i, WR, func() string { return fmt.Sprintf("register %d: read %d", o.Key, v) })
				}
			}
			for _, nw := range c.regNext[o.Key][v] {
				c.edge(i, nw, RW, func() string { return fmt.Sprintf("register %d: read %d, which %s replaced", o.Key, v, "the target") })
			}
		}
	}
	// the final value of a register was written by a transaction the client saw abort (a commit that was reported as a failure)
	for k, fv := range h.FinalReg {
		if fv == 0 {
			continue
		}
		pw, ok := c.regW[k][fv]
		switch {
		case !ok:
			c.find("garbage", "register %d: the final value %d was written by no transaction", k, fv)
		case c.status[pw] == Aborted:
			c.find("G1a", "register %d: the final value %d was written by %s, which aborted", k, fv, h.Name(pw))
		}
	}
	// a committed write must be in the chain
	for i, t := range h.Txns {
		if !c.committed(i) {
			continue
		}
		for _, o := range t.Ops {
			if o.Table == TReg && o.Kind == OpWrite && h.FinalReg[o.Key] != o.Val && len(c.regNext[o.Key][o.Val]) == 0 {
				c.find("lost-write", "%s: its write %d to register %d is neither the final value nor replaced by a later write", h.Name(i), o.Val, o.Key)
			}
		}
	}
}

func (c *checker) valOf(txn, key int) int64 {
	for _, o := range c.h.Txns[txn].Ops {
		if o.Table == TReg && o.Kind == OpWrite && o.Key == key {
			return o.Val
		}
	}
	return 0
}

func (c *checker) inferPred() {
	h := c.h
	inFinal := map[int64]bool{}
	for _, rows := range h.FinalPred {
		for _, v := range rows {
			inFinal[v] = true
		}
	}
	for v, w := range c.predW {
		if c.status[w] == Aborted && inFinal[v] {
			c.find("G1a", "row %d (key %d) was inserted by %s, which aborted, and it is in the final table", v, c.predK[v], c.h.Name(w))
		}
		if c.status[w] == Committed && !inFinal[v] {
			c.find("lost-write", "%s: its row %d (key %d) is not in the final table", c.h.Name(w), v, c.predK[v])
		}
	}
	// the committed inserters by key, for the anti-dependencies of a scan
	byKey := map[int][]int64{}
	for v, k := range c.predK {
		if w := c.predW[v]; c.committed(w) {
			byKey[k] = append(byKey[k], v)
		}
	}
	for k := range byKey {
		sort.Slice(byKey[k], func(a, b int) bool { return byKey[k][a] < byKey[k][b] })
	}
	// The anti-dependencies of a scan go to every committed inserter of its key range whose row it did not see. They are far too many to store one by one
	// (a scan early in the run did not see every later row), so every key has a segment tree over its inserters sorted by row value: a scan adds one edge
	// to each tree node that covers a run of unseen rows (usually a few), and the tree nodes lead down to the inserters. The edges of a tree are
	// auxiliary (kind AUX) and are folded back into one anti-dependency when a cycle is reported.
	trees := map[int]*predTree{}
	treeOf := func(k int) *predTree {
		if t, ok := trees[k]; ok {
			return t
		}
		t := c.buildPredTree(byKey[k])
		trees[k] = t
		return t
	}
	for i, t := range h.Txns {
		if !c.committed(i) {
			continue
		}
		for _, o := range t.Ops {
			if o.Table != TPred || o.Kind != OpScan {
				continue
			}
			var seenByKey map[int][]int
			for _, v := range o.Seen {
				w, ok := c.predW[v]
				switch {
				case !ok:
					c.find("garbage", "%s: scan saw row %d that no transaction inserted", h.Name(i), v)
				case c.status[w] == Aborted:
					c.find("G1a", "%s: scan saw row %d, inserted by %s, which aborted", h.Name(i), v, h.Name(w))
				default:
					c.edge(w, i, WR, func() string { return fmt.Sprintf("scan [%d..%d] saw row %d", o.Lo, o.Hi, v) })
				}
				if ok && c.committed(w) {
					k := c.predK[v]
					if k >= o.Lo && k <= o.Hi {
						if seenByKey == nil {
							seenByKey = map[int][]int{}
						}
						if p, in := treeOf(k).idx[v]; in {
							seenByKey[k] = append(seenByKey[k], p)
						}
					}
				}
			}
			for _, w := range t.Ops { // the rows this transaction inserted itself are not anti-dependencies of its own scan
				if w.Table == TPred && w.Kind == OpInsert && w.Key >= o.Lo && w.Key <= o.Hi {
					if p, in := treeOf(w.Key).idx[w.Val]; in {
						if seenByKey == nil {
							seenByKey = map[int][]int{}
						}
						seenByKey[w.Key] = append(seenByKey[w.Key], p)
					}
				}
			}
			for k := o.Lo; k <= o.Hi; k++ {
				tr := treeOf(k)
				n := len(tr.vals)
				if n == 0 {
					continue
				}
				ps := seenByKey[k]
				sort.Ints(ps)
				k, lo, hi := k, o.Lo, o.Hi
				why := func() string {
					return fmt.Sprintf("scan [%d..%d] did not see a row of key %d that this transaction inserted", lo, hi, k)
				}
				from := 0
				for _, p := range append(ps, n) {
					if p > from {
						c.treeEdges(i, tr, from, p, why)
					}
					if p+1 > from {
						from = p + 1
					}
				}
			}
		}
	}
}

// predTree is the segment tree over the committed inserters of one key, sorted by row value. node[n+j] is the vertex of the inserter of row vals[j];
// node[i] for i < n is an auxiliary vertex whose edges lead to node[2i] and node[2i+1].
type predTree struct {
	vals []int64
	idx  map[int64]int
	node []int
}

func (c *checker) buildPredTree(vals []int64) *predTree {
	n := len(vals)
	t := &predTree{vals: vals, idx: make(map[int64]int, n), node: make([]int, 2*n)}
	for j, v := range vals {
		t.idx[v] = j
		t.node[n+j] = c.vertex[c.predW[v]]
	}
	for i := n - 1; i >= 1; i-- {
		a := c.g.NewAux()
		t.node[i] = a
		c.g.AddAux(a, t.node[2*i])
		c.g.AddAux(a, t.node[2*i+1])
	}
	return t
}

// treeEdges adds the anti-dependency edges of transaction i to the inserters at positions [l, r) of the tree.
func (c *checker) treeEdges(i int, t *predTree, l, r int, why func() string) {
	n := len(t.vals)
	from := c.vertex[i]
	add := func(v int) {
		if v == from {
			return
		}
		c.g.Add(from, v, RWP, why)
	}
	for l, r = l+n, r+n; l < r; l, r = l>>1, r>>1 {
		if l&1 == 1 {
			add(t.node[l])
			l++
		}
		if r&1 == 1 {
			r--
			add(t.node[r])
		}
	}
}
