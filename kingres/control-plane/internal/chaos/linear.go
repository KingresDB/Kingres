// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"fmt"
	"math"
	"sort"
)

// Per-key linearizability of the H-mono register (design 13.2, decision C-a,
// build step 14): the search of Wing and Gong with the memoisation of Lowe,
// written here, with no library. Keys are independent, so each key is its own
// small problem.
//
// The model is a register with the operations "write" and "read". An
// operation that completed ok took effect at one instant between its
// invocation and its completion. A "fail" operation did not happen and is
// dropped. An "info" write may or may not have happened, at any time after its
// invocation (its completion is taken as infinite and it may be left out of the
// order); an "info" read returned nothing and is dropped. A register that was
// never written holds 0.

// DefaultLinearizeBudget bounds the number of search states of one key. A key
// that needs more is reported as undecided, never as passed.
const DefaultLinearizeBudget = 5_000_000

type linOp struct {
	id       int
	write    bool
	value    int64
	invoke   int64
	complete int64 // math.MaxInt64 for an info write
	optional bool  // an info write: may be left out
}

// LinearResult is the outcome for one key.
type LinearResult struct {
	Key       string
	Ops       int
	OK        bool
	Undecided bool   // the state budget ran out
	Detail    string // for a failure: the longest prefix found and the first op that could not follow
}

// CheckLinearizable decides per-key linearizability of the ops of one
// workload (normally WMono). budget <= 0 selects DefaultLinearizeBudget.
func CheckLinearizable(ops []Record, workload string, budget int) []LinearResult {
	if budget <= 0 {
		budget = DefaultLinearizeBudget
	}
	byKey := map[string][]linOp{}
	for _, r := range ops {
		if r.Workload != workload || (r.Op != "read" && r.Op != "write") {
			continue
		}
		switch r.Type {
		case Fail:
			continue
		case Info:
			if r.Op == "read" {
				continue
			}
			byKey[r.Key] = append(byKey[r.Key], linOp{id: r.ID, write: true, value: r.Value, invoke: r.InvokeNs, complete: math.MaxInt64, optional: true})
		case OK:
			byKey[r.Key] = append(byKey[r.Key], linOp{id: r.ID, write: r.Op == "write", value: r.Value, invoke: r.InvokeNs, complete: r.CompleteNs})
		}
	}
	for k, ops := range byKey {
		byKey[k] = dropUnobserved(ops)
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []LinearResult
	for _, k := range keys {
		out = append(out, linearizeKey(k, byKey[k], budget))
	}
	return out
}

func linearizeKey(key string, ops []linOp, budget int) LinearResult {
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].invoke != ops[j].invoke {
			return ops[i].invoke < ops[j].invoke
		}
		return ops[i].id < ops[j].id
	})
	n := len(ops)
	res := LinearResult{Key: key, Ops: n}
	words := (n + 63) / 64
	done := make([]uint64, words)
	required := 0
	for _, o := range ops {
		if !o.optional {
			required++
		}
	}
	type memo struct {
		h1, h2 uint64
		state  int64
	}
	// The set of placed operations is hashed incrementally (two 64-bit
	// Zobrist sums, fixed pseudo-random values), so a state costs O(1) to
	// remember however long the history is.
	z1, z2 := make([]uint64, n), make([]uint64, n)
	for i := range z1 {
		z1[i], z2[i] = splitmix(uint64(2*i+1)), splitmix(uint64(2*i+2))
	}
	var h1, h2 uint64
	seen := map[memo]struct{}{}
	states := 0
	bestDepth, bestOp := -1, -1
	undecided := false

	isDone := func(i int) bool { return done[i/64]&(1<<(uint(i)%64)) != 0 }
	set := func(i int, v bool) {
		if v {
			done[i/64] |= 1 << (uint(i) % 64)
		} else {
			done[i/64] &^= 1 << (uint(i) % 64)
		}
	}

	var dfs func(state int64, remaining, depth int) bool
	dfs = func(state int64, remaining, depth int) bool {
		if remaining == 0 {
			return true
		}
		mk := memo{h1, h2, state}
		if _, ok := seen[mk]; ok {
			return false
		}
		states++
		if states > budget {
			undecided = true
			return false
		}
		seen[mk] = struct{}{}
		// The earliest completion among the operations not yet placed: an
		// operation invoked after it cannot come first.
		minComplete := int64(math.MaxInt64)
		for i := 0; i < n; i++ {
			if !isDone(i) && ops[i].complete < minComplete {
				minComplete = ops[i].complete
			}
		}
		for i := 0; i < n; i++ {
			if isDone(i) {
				continue
			}
			o := ops[i]
			if o.invoke > minComplete {
				break // sorted by invocation: none of the rest can be first
			}
			next := state
			if o.write {
				next = o.value
			} else if o.value != state {
				if depth > bestDepth {
					bestDepth, bestOp = depth, o.id
				}
				continue
			}
			set(i, true)
			h1 ^= z1[i]
			h2 ^= z2[i]
			rem := remaining
			if !o.optional {
				rem--
			}
			if dfs(next, rem, depth+1) {
				return true
			}
			set(i, false)
			h1 ^= z1[i]
			h2 ^= z2[i]
			if undecided {
				return false
			}
		}
		return false
	}
	if dfs(0, required, 0) {
		res.OK = true
		return res
	}
	if undecided {
		res.Undecided = true
		res.Detail = fmt.Sprintf("the search of key %s stopped after %d states", key, budget)
		return res
	}
	res.Detail = fmt.Sprintf("no order of the %d operations of key %s explains the reads; the search got furthest with %d operations placed and could not place read %d", n, key, bestDepth, bestOp)
	return res
}

// checkLinear is the step of Check that runs when Config.Linearizable is set.
func checkLinear(h *History, cfg Config, res *Result, _ PlanObs) error {
	if !cfg.Linearizable {
		return nil
	}
	for _, r := range CheckLinearizable(h.Ops, WMono, cfg.LinearizeBudget) {
		switch {
		case r.Undecided:
			res.violate("HL", "linearizability_undecided", "%s", r.Detail)
		case !r.OK:
			res.violate("HL", "not_linearizable", "%s", r.Detail)
		}
	}
	return nil
}

func splitmix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// dropUnobserved removes the writes that may be left out of the order (an "info" write) and whose value no completed read of
// the key returned: with or without them every read is explained the same way, and a history with hundreds of such writes (a
// client that lost its connection many times under a fault) would otherwise make the search explode.
func dropUnobserved(ops []linOp) []linOp {
	read := map[int64]bool{}
	for _, o := range ops {
		if !o.write {
			read[o.value] = true
		}
	}
	out := ops[:0:0]
	for _, o := range ops {
		if o.optional && !read[o.value] {
			continue
		}
		out = append(out, o)
	}
	return out
}
