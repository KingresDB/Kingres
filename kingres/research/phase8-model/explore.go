// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"fmt"
	"hash/maphash"
	"unsafe"
)

// Result is the outcome of one exhaustive exploration.
type Result struct {
	States    int
	Depth     int
	Bad       bool     // a state in which a statement returned a fractured result
	Ran       bool     // some run reached a successful statement (liveness evidence)
	Trace     []string // the shortest counterexample, when Bad
	Truncated bool
}

var seed1, seed2 = maphash.MakeSeed(), maphash.MakeSeed()

func key(s *State) [2]uint64 {
	b := unsafe.Slice((*byte)(unsafe.Pointer(s)), unsafe.Sizeof(*s))
	return [2]uint64{maphash.Bytes(seed1, b), maphash.Bytes(seed2, b)}
}

type item struct {
	s  State
	id int32
}

// explore walks every reachable state breadth first (so the first counterexample is a
// shortest one). A state in which the reader ran is terminal.
func explore(c *Cfg, limit int) Result {
	var res Result
	roots := initial(c)
	seen := make(map[[2]uint64]int32, 1<<16)
	var parent []int32
	var mv []Move
	var frontier []item
	for i := range roots {
		k := key(&roots[i])
		if _, ok := seen[k]; ok {
			continue
		}
		id := int32(len(parent))
		seen[k] = id
		parent = append(parent, -1)
		mv = append(mv, Move{A: int8(i)})
		frontier = append(frontier, item{roots[i], id})
	}
	badID := int32(-1)
	for len(frontier) > 0 && badID < 0 {
		res.Depth++
		var next []item
		for _, it := range frontier {
			for _, sc := range succ(c, &it.s) {
				k := key(&sc.S)
				if _, ok := seen[k]; ok {
					continue
				}
				id := int32(len(parent))
				seen[k] = id
				parent = append(parent, it.id)
				mv = append(mv, sc.M)
				if sc.S.R.Phase == rRan {
					res.Ran = true
				}
				if sc.S.R.Phase == rRanBad {
					badID = id
					break
				}
				next = append(next, item{sc.S, id})
			}
			if badID >= 0 {
				break
			}
			if len(parent) > limit {
				res.Truncated = true
				break
			}
		}
		if res.Truncated {
			break
		}
		frontier = next
	}
	res.States = len(parent)
	if badID >= 0 {
		res.Bad = true
		var chain []int32
		for id := badID; id >= 0; id = parent[id] {
			chain = append(chain, id)
		}
		for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
			chain[i], chain[j] = chain[j], chain[i]
		}
		cur := roots[mv[chain[0]].A]
		res.Trace = append(res.Trace, "start: "+c.describe(&cur)+" parts="+partsText(c, &cur))
		for _, id := range chain[1:] {
			want := mv[id]
			found := false
			for _, sc := range succ(c, &cur) {
				if sc.M == want {
					cur = sc.S
					found = true
					break
				}
			}
			if !found {
				res.Trace = append(res.Trace, "replay failed")
				break
			}
			res.Trace = append(res.Trace, fmt.Sprintf("%-70s [%s]", want.String(), c.describe(&cur)))
		}
	}
	return res
}

func partsText(c *Cfg, s *State) string {
	out := ""
	for d := 0; d < c.ND; d++ {
		out += fmt.Sprintf("D%d={", d)
		for g := 0; g < c.NG; g++ {
			if bit(s.D[d].Parts, g) {
				out += fmt.Sprintf("g%d", g)
			}
		}
		out += fmt.Sprintf(" origin g%d} ", s.D[d].Origin)
	}
	return out
}
