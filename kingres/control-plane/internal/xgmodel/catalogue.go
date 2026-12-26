// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgmodel

import (
	"fmt"
	"math/rand"
)

// The keys of the library scenarios: x and z live on node 0, y and u on node 1.
const (
	kx = 0
	kz = 1
	ky = 2
	ku = 3
)

func R(k int) Op                                 { return Op{Key: k} }
func W(k int) Op                                 { return Op{Key: k, Write: true} }
func RF(k, fl int) Op                            { return Op{Key: k, Flags: fl} }
func WF(k, fl int) Op                            { return Op{Key: k, Write: true, Flags: fl} }
func prog(origin int, hint bool, ops ...Op) Prog { return Prog{Origin: origin, Hint: hint, Ops: ops} }

func two() []int { return []int{0, 0, 1, 1} }

// Library is the set of curated scenarios: the shapes the design names (issue 54, trap 1, trap 2, the long fork), and the ones the mutants need.
func Library() []*Scenario {
	var out []*Scenario
	add := func(name, note string, g int, keys []int, progs ...Prog) {
		out = append(out, &Scenario{Name: name, Note: note, G: g, KeyNode: keys, Progs: progs})
	}
	for _, h := range []struct {
		name   string
		ha, hb bool
	}{{"no hint", false, false}, {"both hinted", true, true}, {"one hinted", true, false}} {
		add("issue54 "+h.name, "write skew: both read both wallets, each writes its own", 2, two(),
			prog(0, h.ha, R(kx), R(ky), W(kx)),
			prog(1, h.hb, R(kx), R(ky), W(ky)))
	}
	for _, h := range []struct {
		name   string
		hp, hq bool
	}{{"no hint", false, false}, {"both hinted", true, true}, {"reader hinted", false, true}} {
		add("trap1 fractured read "+h.name, "Q reads x, P writes x and y and commits, Q reads y", 2, two(),
			prog(0, h.hq, R(kx), R(ky)),
			prog(1, h.hp, W(kx), W(ky)))
	}
	add("trap1 fractured read, local group second", "the first group is remote, the local one second", 2, two(),
		prog(0, false, R(ky), R(kx)),
		prog(1, false, W(kx), W(ky)))
	add("trap2 pivot across groups", "T_in -rw-> P -rw-> T_out, closed by Q through T_out -wr-> Q -rw-> T_in", 2, two(),
		prog(0, false, R(kx), W(kz)), // T_in (single group)
		prog(0, false, R(ky), W(kx)), // P (cross-group)
		prog(1, false, W(ky)),        // T_out (single group)
		prog(1, false, R(ky), R(kz))) // Q (cross-group)
	add("trap2 pivot across groups, hinted", "the same with the cross-group ones hinted", 2, two(),
		prog(0, false, R(kx), W(kz)),
		prog(0, true, R(ky), W(kx)),
		prog(1, false, W(ky)),
		prog(1, true, R(ky), R(kz)))
	add("long fork", "two single-group writes, two cross-group readers that see them in opposite orders", 2, two(),
		prog(0, false, W(kx)),
		prog(1, false, W(ky)),
		prog(0, false, R(kx), R(ky)),
		prog(1, false, R(ky), R(kx)))
	add("long fork, hinted readers", "", 2, two(),
		prog(0, false, W(kx)),
		prog(1, false, W(ky)),
		prog(0, true, R(kx), R(ky)),
		prog(1, true, R(ky), R(kx)))
	add("reference table", "T reads the reference table locally and writes y; U reads y and writes the reference table on every node", 2, two(),
		prog(0, false, RF(0, FRef), W(ky)),
		prog(1, false, R(ky), WF(0, FRef), WF(1, FRef)))
	add("declared read-only", "a READ ONLY transaction that reaches a second group is refused", 2, two(),
		Prog{Origin: 0, DeclRO: true, Ops: []Op{R(kx), R(ky)}},
		prog(1, false, W(kx), W(ky)))
	add("bucket move", "the cut-over writes x and y in one transaction; a reader reads both", 2, two(),
		Prog{Origin: 1, Move: true, Ops: []Op{W(kx), W(ky)}},
		prog(0, false, R(kx), R(ky)))
	add("savepoint", "Q reaches the second group inside a savepoint that is rolled back", 2, two(),
		prog(0, false, R(kx), RF(ky, FSP), R(ky)),
		prog(1, false, W(kx), W(ky)))
	add("caught failure", "a late gate fails and the application catches it", 2, two(),
		prog(0, false, R(kx), RF(ky, FCatch), R(ky)),
		prog(1, false, W(kx), W(ky)))
	add("two roles", "a statement of a second role on a node that already has a branch", 2, two(),
		prog(0, false, R(kx), R(ky), RF(kx, FRole2)),
		prog(0, false, W(kx), W(kz)))
	add("mode switch", "SET LOCAL mode warn after the first group", 2, two(),
		prog(0, false, R(kx), RF(ky, FWarn)),
		prog(1, false, W(kx), W(ky)))
	return out
}

// Enumerate is the systematic bound: every set of three transactions over two groups with one key each (x on node 0, y on node 1), one or two
// statements per transaction, either origin, with and without the hint. It is the "exhaustive small model" of the plan.
func Enumerate() []*Scenario {
	var progs []Prog
	opsOf := func() [][]Op {
		base := []Op{R(0), W(0), R(1), W(1)}
		var seqs [][]Op
		for _, a := range base {
			seqs = append(seqs, []Op{a})
		}
		for _, a := range base {
			for _, b := range base {
				seqs = append(seqs, []Op{a, b})
			}
		}
		return seqs
	}()
	for _, o := range opsOf {
		for origin := 0; origin < 2; origin++ {
			for _, h := range []bool{false, true} {
				progs = append(progs, Prog{Origin: origin, Hint: h, Ops: o})
			}
		}
	}
	var out []*Scenario
	n := len(progs)
	for i := 0; i < n; i++ {
		for j := i; j < n; j++ {
			for k := j; k < n; k++ {
				out = append(out, &Scenario{Name: fmt.Sprintf("enum-%d-%d-%d", i, j, k), G: 2, KeyNode: []int{0, 1}, Progs: []Prog{progs[i], progs[j], progs[k]}})
			}
		}
	}
	return out
}

// RandomScenario draws a scenario of the shape a mutant needs. The discovery of the run tries them in the order of i, so it is repeatable.
func RandomScenario(rng *rand.Rand, mutant, i int) *Scenario {
	g := 2
	keys := two()
	if rng.Intn(5) == 0 {
		g = 3
		keys = []int{0, 1, 2, 0}
	}
	nT := 2 + rng.Intn(3)
	sc := &Scenario{Name: fmt.Sprintf("random-m%d-%d", mutant, i), G: g, KeyNode: keys}
	flagProb := func(p float64) bool { return rng.Float64() < p }
	for t := 0; t < nT; t++ {
		p := Prog{Origin: rng.Intn(g)}
		p.Hint = flagProb(0.3)
		if mutant == M17ReadOnlyBranchSkipsBump {
			p.DeclRO = flagProb(0.5)
			if p.DeclRO {
				p.Hint = flagProb(0.2)
			}
		}
		if mutant == M9MoveNotCrossGroup && flagProb(0.4) {
			p.Move = true
		}
		n := 1 + rng.Intn(3)
		for o := 0; o < n; o++ {
			k := rng.Intn(len(keys))
			write := flagProb(0.45) && !p.DeclRO
			op := Op{Key: k, Write: write}
			switch mutant {
			case M7SavepointNoDoom:
				if flagProb(0.35) {
					op.Flags |= FSP
				}
			case M16FailedGateCaught:
				if flagProb(0.35) {
					op.Flags |= FCatch
				}
			case M13ModeNotLatched:
				if flagProb(0.3) {
					op.Flags |= FWarn
				}
			case M12SecondSession:
				if flagProb(0.35) {
					op.Flags |= FRole2
				}
			case M8RefReadNotCounted:
				if flagProb(0.35) {
					if write {
						// a write to a reference table goes to every node
						for nd := 0; nd < g; nd++ {
							p.Ops = append(p.Ops, Op{Key: nd, Write: true, Flags: FRef})
						}
						continue
					}
					op = Op{Key: p.Origin, Flags: FRef}
				}
			}
			p.Ops = append(p.Ops, op)
		}
		if len(p.Ops) > 4 {
			p.Ops = p.Ops[:4]
		}
		sc.Progs = append(sc.Progs, p)
	}
	return sc
}

// UnmutatedRandom is the random family that the unmutated model must pass (a clean run needs no counterexample on it either): perMix scenarios for
// each of the seventeen flag mixes of RandomScenario, every other one on three groups.
func UnmutatedRandom(perMix int) []*Scenario {
	var out []*Scenario
	for mix := 1; mix <= 17; mix++ {
		rng := rand.New(rand.NewSource(int64(91000 + mix)))
		for i := 0; i < perMix; i++ {
			var sc *Scenario
			for try := 0; try < 40; try++ {
				sc = RandomScenario(rng, mix, i)
				if i%2 == 0 || sc.G == 3 {
					break
				}
			}
			sc.Name = fmt.Sprintf("urandom-mix%d-%d", mix, i)
			out = append(out, sc)
		}
	}
	return out
}

// enumWide adds two more bounded families to the enumeration: four transactions of two statements each over two groups (no hint; the hint is covered by the 3-transaction family), and three transactions over three groups (no hint), every origin; every statement pair touches two groups.
func enumWide(which int) []*Scenario {
	var out []*Scenario
	mk := func(groups, txns int, name string, hints []bool) {
		var progs []Prog
		for g1 := 0; g1 < groups; g1++ {
			for g2 := 0; g2 < groups; g2++ {
				if g1 == g2 || (groups == 2 && g1 > g2 && false) {
					continue
				}
				for _, w1 := range []bool{false, true} {
					for _, w2 := range []bool{false, true} {
						for origin := 0; origin < groups; origin++ {
							for _, h := range hints {
								progs = append(progs, Prog{Origin: origin, Hint: h, Ops: []Op{{Key: g1, Write: w1}, {Key: g2, Write: w2}}})
							}
						}
					}
				}
			}
		}
		keys := make([]int, groups)
		for i := range keys {
			keys[i] = i
		}
		idx := make([]int, txns)
		var rec func(pos, from int)
		rec = func(pos, from int) {
			if pos == txns {
				sc := &Scenario{Name: fmt.Sprintf("%s-%v", name, idx), G: groups, KeyNode: keys}
				for _, i := range idx {
					sc.Progs = append(sc.Progs, progs[i])
				}
				out = append(out, sc)
				return
			}
			for i := from; i < len(progs); i++ {
				idx[pos] = i
				rec(pos+1, i)
			}
		}
		rec(0, 0)
	}
	if which == 4 {
		mk(2, 4, "enum4x2", []bool{false})
	} else {
		mk(3, 3, "enum3x3", []bool{false})
	}
	return out
}

// Enumerate4 is the family of four transactions of two statements each over two groups; Enumerate3x3 the one of three transactions over three groups.
func Enumerate4() []*Scenario   { return enumWide(4) }
func Enumerate3x3() []*Scenario { return enumWide(3) }
