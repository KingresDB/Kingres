// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package xgcheck is the independent anomaly checker for SERIALIZABLE transactions across shard groups (issue 99, test plan T3 and T4).
//
// It is written from the design and the test plan only, with no dependency on the extension code and none on Elle. It has three parts:
// the workloads that run against a real cluster (work.go), the history checker that infers a dependency graph from what the transactions
// observed and finds cycles in it (infer.go, graph.go), and a few in-memory engines that give the checker known histories to be tested
// against (sim.go). The exhaustive model of the design (T0) is the separate package xgmodel.
package xgcheck

import (
	"fmt"
	"sort"
	"strings"
)

// EdgeKind is the kind of a dependency edge. The order is the order of the classification: a cycle is named after the weakest kinds it needs.
type EdgeKind int

const (
	// WW: the target overwrote a version the source wrote (or appended after the source's element).
	WW EdgeKind = iota
	// WR: the target read a version the source wrote.
	WR
	// RW: the source read a version (or list prefix) that the target's write came after: an anti-dependency on an item.
	RW
	// RWP: the same, but the source's read was a predicate (a range count or scan) and the target inserted a row into it (a phantom edge).
	RWP
	// AUX is an internal edge of a segment tree that stands for a set of predicate anti-dependencies (see inferPred); it is never shown.
	AUX
)

func (k EdgeKind) String() string {
	switch k {
	case WW:
		return "ww"
	case WR:
		return "wr"
	case RW:
		return "rw"
	case RWP:
		return "rw(pred)"
	case AUX:
		return "aux"
	}
	return "?"
}

// Edge is one dependency u -> v with the evidence that makes it.
type Edge struct {
	From, To int // indexes of transactions
	Kind     EdgeKind
	Why      string        // for the report: the key and the elements that make the edge
	whyF     func() string // builds Why when the edge is shown (the text of an edge nobody prints is never made)
}

// Graph is the dependency graph of the committed transactions.
type Graph struct {
	// visits counts the vertices a path search has taken from its queue; the searches of one kind stop looking for a shorter cycle once it passes SearchLimit
	// (a component of tens of thousands of transactions would otherwise take hours). Capped counts the searches that stopped early.
	visits, SearchLimit, Capped int
	stamp                       []int
	prevE                       []Edge
	epoch                       int
	N                           int
	Out                         [][]Edge
	has                         map[uint64]struct{}
	nReal                       int // vertices below this are transactions; the ones above are auxiliary tree nodes
}

// NewGraph makes a graph of n vertices.
func NewGraph(n int) *Graph {
	return &Graph{N: n, nReal: n, Out: make([][]Edge, n), has: map[uint64]struct{}{}}
}

// Add adds an edge once per (from, to, kind); a self edge is never added.
func (g *Graph) Add(from, to int, kind EdgeKind, why func() string) {
	if from == to {
		return
	}
	k := uint64(from)<<34 | uint64(to)<<3 | uint64(kind)
	if _, ok := g.has[k]; ok {
		return
	}
	g.has[k] = struct{}{}
	g.Out[from] = append(g.Out[from], Edge{From: from, To: to, Kind: kind, whyF: why})
}

// Class is the name of an anomaly class (Adya and Elle names).
type Class string

const (
	ClassG0       Class = "G0"            // a cycle of write-write edges only
	ClassG1c      Class = "G1c"           // a cycle of write-write and write-read edges
	ClassGSingle  Class = "G-single"      // a cycle with exactly one anti-dependency (a fractured read or a read skew)
	ClassG2Item   Class = "G2-item"       // a cycle with two or more item anti-dependencies (write skew, long fork)
	ClassG2Pred   Class = "G2-predicate"  // a cycle that needs a predicate anti-dependency (a phantom)
	ClassSkewPred Class = "G-single-pred" // exactly one anti-dependency, and it is a predicate one
)

// Cycle is a found cycle: the edges in order, the first edge's From is the last edge's To.
type Cycle struct {
	Class Class
	Edges []Edge
}

// Describe renders a cycle for the report. name gives the text of a transaction vertex.
func (c Cycle) Describe(name func(int) string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s cycle of %d transactions:", c.Class, len(c.Edges))
	for _, e := range c.Edges {
		fmt.Fprintf(&b, "\n    %s --%s--> %s   [%s]", name(e.From), e.Kind, name(e.To), e.Text())
	}
	return b.String()
}

// scc returns the strongly connected components with more than one vertex (Tarjan, iterative).
func (g *Graph) scc() [][]int { return g.sccF(anyKind) }

// sccF is scc over the edges of the allowed kinds only.
func (g *Graph) sccF(allowed func(EdgeKind) bool) [][]int {
	index := make([]int, g.N)
	low := make([]int, g.N)
	on := make([]bool, g.N)
	for i := range index {
		index[i] = -1
	}
	var stack []int
	var out [][]int
	next := 0
	type frame struct{ v, i int }
	for s := 0; s < g.N; s++ {
		if index[s] != -1 {
			continue
		}
		call := []frame{{s, 0}}
		index[s], low[s] = next, next
		next++
		stack = append(stack, s)
		on[s] = true
		for len(call) > 0 {
			f := &call[len(call)-1]
			v := f.v
			if f.i < len(g.Out[v]) {
				e := g.Out[v][f.i]
				f.i++
				if !allowed(e.Kind) {
					continue
				}
				w := e.To
				if index[w] == -1 {
					index[w], low[w] = next, next
					next++
					stack = append(stack, w)
					on[w] = true
					call = append(call, frame{w, 0})
				} else if on[w] && index[w] < low[v] {
					low[v] = index[w]
				}
				continue
			}
			if low[v] == index[v] {
				var comp []int
				for {
					w := stack[len(stack)-1]
					stack = stack[:len(stack)-1]
					on[w] = false
					comp = append(comp, w)
					if w == v {
						break
					}
				}
				if len(comp) > 1 {
					sort.Ints(comp)
					out = append(out, comp)
				}
			}
			call = call[:len(call)-1]
			if len(call) > 0 {
				p := call[len(call)-1].v
				if low[v] < low[p] {
					low[p] = low[v]
				}
			}
		}
	}
	return out
}

// path finds a shortest path from a to b that uses only edges whose kind is allowed and stays inside the vertex set in. It returns the edges.
func (g *Graph) path(a, b int, allowed func(EdgeKind) bool, in []bool) ([]Edge, bool) {
	if a == b {
		return nil, true
	}
	if len(g.stamp) != g.N {
		g.stamp = make([]int, g.N)
		g.prevE = make([]Edge, g.N)
		g.epoch = 0
	}
	g.epoch++
	stamp, ep, prev := g.stamp, g.epoch, g.prevE
	stamp[a] = ep
	queue := []int{a}
	for len(queue) > 0 {
		v := queue[0]
		g.visits++
		queue = queue[1:]
		for _, e := range g.Out[v] {
			if !allowed(e.Kind) || !in[e.To] || stamp[e.To] == ep {
				continue
			}
			stamp[e.To] = ep
			prev[e.To] = e
			if e.To == b {
				var rev []Edge
				for x := b; x != a; x = prev[x].From {
					rev = append(rev, prev[x])
				}
				for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
					rev[i], rev[j] = rev[j], rev[i]
				}
				return rev, true
			}
			queue = append(queue, e.To)
		}
	}
	return nil, false
}

func anyKind(EdgeKind) bool  { return true }
func wwOnly(k EdgeKind) bool { return k == WW }
func wwwr(k EdgeKind) bool   { return k == WW || k == WR }
func noRW(k EdgeKind) bool   { return k == WW || k == WR }
func isRW(k EdgeKind) bool   { return k == RW || k == RWP }
func classOf(edges []Edge) Class { // by the anti-dependencies the cycle holds
	rw, pred := 0, 0
	for _, e := range edges {
		if isRW(e.Kind) {
			rw++
			if e.Kind == RWP {
				pred++
			}
		}
	}
	switch {
	case rw == 0:
		for _, e := range edges {
			if e.Kind == WR {
				return ClassG1c
			}
		}
		return ClassG0
	case rw == 1 && pred == 1:
		return ClassSkewPred
	case rw == 1:
		return ClassGSingle
	case pred > 0:
		return ClassG2Pred
	}
	return ClassG2Item
}

// FindCycles looks, in every strongly connected component, for the weakest cycle first (as Elle does): ww only, then ww and wr, then exactly one
// anti-dependency, then any cycle. It returns at most one cycle per component and class, the shortest it finds. The classes without an
// anti-dependency are searched only inside the strongly connected components of the graph restricted to their edge kinds (so a search that cannot
// succeed is never started), and every search stops looking for a shorter cycle once it has used SearchLimit queue visits.
func (g *Graph) FindCycles() []Cycle {
	var out []Cycle
	// the component id of every vertex in the graph without anti-dependencies, and the sub-components of the two weak classes
	noRWComp := make([]int, g.N)
	for i := range noRWComp {
		noRWComp[i] = -1
	}
	for ci, sub := range g.sccF(noRW) {
		for _, v := range sub {
			noRWComp[v] = ci
		}
	}
	wwSubs := g.sccF(wwOnly)
	wwwrSubs := g.sccF(wwwr)
	for _, comp := range g.scc() {
		in := make([]bool, g.N)
		for _, v := range comp {
			in[v] = true
		}
		found := map[Class]bool{}
		add := func(edges []Edge) {
			c := classOf(edges)
			if found[c] {
				return
			}
			found[c] = true
			out = append(out, Cycle{Class: c, Edges: edges})
		}
		// shortest cycle that starts with an edge from the candidate vertices, with the allowed kinds, inside the vertex set sub
		shortest := func(vs []int, sub []bool, allowed func(EdgeKind) bool, must func(EdgeKind) bool) []Edge {
			var best []Edge
			g.visits = 0
			for _, v := range vs {
				if g.capped() && best != nil {
					break
				}
				if g.isAux(v) {
					continue
				}
				for _, e := range g.Out[v] {
					if !sub[e.To] || !allowed(e.Kind) || (must != nil && !must(e.Kind)) {
						continue
					}
					p, ok := g.path(e.To, v, allowed, sub)
					if !ok {
						continue
					}
					cyc := append([]Edge{e}, p...)
					if best == nil || len(cyc) < len(best) {
						best = cyc
					}
				}
			}
			return best
		}
		weak := func(subs [][]int, allowed func(EdgeKind) bool) {
			var best []Edge
			for _, sub := range subs {
				if !in[sub[0]] {
					continue
				}
				m := make([]bool, g.N)
				for _, v := range sub {
					m[v] = true
				}
				if c := shortest(sub, m, allowed, nil); c != nil && (best == nil || len(c) < len(best)) {
					best = c
				}
			}
			if best != nil {
				add(best)
			}
		}
		weak(wwSubs, wwOnly)
		weak(wwwrSubs, wwwr)
		// exactly one anti-dependency: an rw edge u->v with a path v->u without any (u and v are in one component of the graph without them)
		var single []Edge
		g.visits = 0
		for _, v := range comp {
			if g.capped() && single != nil {
				break
			}
			for _, e := range g.Out[v] {
				if !in[e.To] || !isRW(e.Kind) {
					continue
				}
				allowed := noRW
				if g.isAux(e.To) {
					allowed = noRWAux // the edge enters a tree of inserted rows: the path starts inside it
				} else if noRWComp[v] == -1 || noRWComp[v] != noRWComp[e.To] {
					continue
				}
				if p, ok := g.path(e.To, v, allowed, in); ok {
					cyc := append([]Edge{e}, p...)
					if single == nil || len(cyc) < len(single) {
						single = cyc
					}
				}
			}
		}
		if single != nil {
			add(single)
		}
		// then the shortest cycle that goes through an anti-dependency of each kind (two or more of them)
		for _, want := range []func(EdgeKind) bool{func(k EdgeKind) bool { return k == RW }, func(k EdgeKind) bool { return k == RWP }} {
			var best []Edge
			g.visits = 0
			for _, v := range comp {
				if g.capped() && best != nil {
					break
				}
				for _, e := range g.Out[v] {
					if !in[e.To] || !want(e.Kind) {
						continue
					}
					p, ok := g.path(e.To, v, anyKind, in)
					if !ok {
						continue
					}
					cyc := append([]Edge{e}, p...)
					if classOf(cyc) == ClassGSingle || classOf(cyc) == ClassSkewPred {
						continue // already reported by the search above
					}
					if best == nil || len(cyc) < len(best) {
						best = cyc
					}
				}
			}
			if best != nil {
				add(best)
			}
		}
		if len(found) == 0 { // a component with only paths that the filters above missed: report any cycle
			if c := shortest(comp, in, anyKind, nil); c != nil {
				add(c)
			}
		}
	}
	return out
}

// capped says whether the current search has used its budget (and records it once).
func (g *Graph) capped() bool {
	limit := g.SearchLimit
	if limit == 0 {
		limit = 300_000
	}
	if g.visits > limit {
		g.Capped++
		g.visits = 0
		return true
	}
	return false
}

// Text is the reason of the edge.
func (e Edge) Text() string {
	if e.whyF != nil {
		return e.whyF()
	}
	return e.Why
}

// NewAux adds an auxiliary vertex (a node of a segment tree over inserted rows) and returns its number.
func (g *Graph) NewAux() int {
	g.Out = append(g.Out, nil)
	g.N++
	return g.N - 1
}

// AddAux adds an internal tree edge without the duplicate check.
func (g *Graph) AddAux(from, to int) {
	g.Out[from] = append(g.Out[from], Edge{From: from, To: to, Kind: AUX})
}

func (g *Graph) isAux(v int) bool { return v >= g.nReal }

// noRWAux is noRW plus the internal tree edges (a path that starts inside a tree node).
func noRWAux(k EdgeKind) bool { return k == WW || k == WR || k == AUX }

// collapse replaces every run of a predicate edge into a tree and the internal edges below it by the single anti-dependency it stands for.
func (g *Graph) collapse(edges []Edge) []Edge {
	var out []Edge
	for i := 0; i < len(edges); i++ {
		e := edges[i]
		if e.Kind == RWP && g.isAux(e.To) {
			j := i + 1
			for j < len(edges) && edges[j].Kind == AUX {
				j++
			}
			// edges[j-1] is the last internal edge and ends at the inserter
			if j > i+1 {
				e.To = edges[j-1].To
			}
			out = append(out, e)
			i = j - 1
			continue
		}
		out = append(out, e)
	}
	return out
}
