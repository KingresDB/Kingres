// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgmodel

import (
	"fmt"
	"io"
	"math/rand"
	"sort"
	"strings"
	"sync"
)

// Explore is the configuration of the explorations of one run.
type Explore struct {
	MaxStates int  // states of one exploration (an exploration that reaches it is reported as truncated, never as passed silently)
	Workers   int  // explorations in parallel
	Crash     bool // a crash of the origin at every step
	Enumerate bool // also the systematic enumeration of the small shapes
	Wide      bool // also the 3-transaction family over three groups (the longest)
	// Sample is the number of random scenarios per mutant that the discovery tries when no library scenario kills it.
	Sample int
	// RandomPerMix is the number of random scenarios per flag mix (seventeen mixes, two and three groups) that the unmutated model must also pass.
	RandomPerMix int
}

// DefaultExplore is the bound of a normal run.
func DefaultExplore() Explore {
	return Explore{MaxStates: 400000, Workers: 6, Crash: true, Sample: 3000, RandomPerMix: 20}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// formatting

func (w *world) opText(t int, i uint8) string {
	p := w.prog(t)
	if int(i) >= len(p.Ops) {
		return ""
	}
	op := p.Ops[i]
	kind := "read"
	if op.Write {
		kind = "write"
	}
	name := keyName(w, op)
	var fl []string
	if op.Flags&FRef != 0 {
		fl = append(fl, "reference table")
	}
	if op.Flags&FRole2 != 0 {
		fl = append(fl, "second role")
	}
	if op.Flags&FSP != 0 {
		fl = append(fl, "in a savepoint that is rolled back")
	}
	if op.Flags&FCatch != 0 {
		fl = append(fl, "error caught")
	}
	if op.Flags&FWarn != 0 {
		fl = append(fl, "SET LOCAL mode warn before")
	}
	s := fmt.Sprintf("%s %s", kind, name)
	if len(fl) > 0 {
		s += " (" + strings.Join(fl, ", ") + ")"
	}
	return s
}

func keyName(w *world, op Op) string {
	if op.Flags&FRef != 0 {
		return fmt.Sprintf("ref@n%d", op.Key)
	}
	names := []string{"x", "z", "y", "u", "q", "r", "s", "p"}
	if op.Key < len(names) {
		return fmt.Sprintf("%s@n%d", names[op.Key], w.keyNode[op.Key])
	}
	return fmt.Sprintf("k%d@n%d", op.Key, w.keyNode[op.Key])
}

// Describe prints a scenario.
func (sc *Scenario) Describe() string {
	w := newWorld(sc, 0, false)
	var b strings.Builder
	fmt.Fprintf(&b, "scenario %q, %d nodes: %s\n", sc.Name, sc.G, sc.Note)
	for t, p := range sc.Progs {
		var ops []string
		for i := range p.Ops {
			ops = append(ops, w.opText(t, uint8(i)))
		}
		fl := ""
		if p.Hint {
			fl += " hint"
		}
		if p.DeclRO {
			fl += " READ-ONLY"
		}
		if p.Move {
			fl += " bucket-move"
		}
		fmt.Fprintf(&b, "  T%d origin n%d%s: %s\n", t, p.Origin, fl, strings.Join(ops, "; "))
	}
	return b.String()
}

// FormatTrace prints a counterexample.
func FormatTrace(sc *Scenario, mutant int, trace []Step) string {
	w := newWorld(sc, mutant, false)
	var b strings.Builder
	for i, st := range trace {
		line := st.String()
		if st.Kind == skOp {
			line = fmt.Sprintf("T%d statement %d on node %d: %s", st.T, st.I, st.N, w.opText(int(st.T), st.I))
		}
		fmt.Fprintf(&b, "    %2d. %s\n", i+1, line)
	}
	return b.String()
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// the run

// MutantReport is the outcome for one mutant.
type MutantReport struct {
	Mutant     int
	Name       string
	Killed     bool
	Scenario   string
	Trace      []string
	Liveness   string
	States     int
	Scenarios  int
	Truncated  int
	FoundBy    string // library or discovery
	ScenarioTx string
}

// Report is the outcome of RunAll.
type Report struct {
	Pass bool
	// the unmutated model
	Scenarios      int
	States         int
	Truncated      int
	Stuck          int
	Violations     int
	LateWaits      int
	Counterexample string
	Mutants        []MutantReport
}

// ListAll prints the library and the mutants.
func ListAll(out io.Writer) {
	for _, sc := range Library() {
		fmt.Fprint(out, sc.Describe())
	}
	var ms []int
	for m := range MutantNames {
		ms = append(ms, m)
	}
	sort.Ints(ms)
	for _, m := range ms {
		fmt.Fprintf(out, "mutant %2d: %s\n", m, MutantNames[m])
	}
}

type job struct {
	sc     *Scenario
	mutant int
}

func runJobs(cfg Explore, jobs []job, stopOnViolation bool) []Outcome {
	out := make([]Outcome, len(jobs))
	var wg sync.WaitGroup
	ch := make(chan int)
	var mu sync.Mutex
	stop := false
	for i := 0; i < cfg.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range ch {
				mu.Lock()
				s := stop
				mu.Unlock()
				if s {
					continue
				}
				o := Explore1(jobs[idx].sc, jobs[idx].mutant, cfg)
				if o.Truncated && jobs[idx].mutant == 0 && o.Violation == nil {
					// the unmutated model must be proved, not sampled: one more try with a bound ten times larger
					big := cfg
					big.MaxStates = cfg.MaxStates * 10
					o = Explore1(jobs[idx].sc, 0, big)
				}
				out[idx] = o
				if stopOnViolation && o.Violation != nil {
					mu.Lock()
					stop = true
					mu.Unlock()
				}
			}
		}()
	}
	for i := range jobs {
		ch <- i
	}
	close(ch)
	wg.Wait()
	return out
}

// Explore1 explores one scenario under one mutant.
func Explore1(sc *Scenario, mutant int, cfg Explore) Outcome {
	return ExploreOne(sc, mutant, cfg.Crash, cfg.MaxStates)
}

// RunAll runs the unmutated model over the library (and the enumeration), then every mutant until a counterexample is found, and prints a report.
func RunAll(cfg Explore, only string, out io.Writer, trace bool) *Report {
	rep := &Report{Pass: true}
	wantMutant := 0
	if only != "" {
		fmt.Sscan(only, &wantMutant)
	}
	lib := Library()
	if wantMutant == 0 {
		type family struct {
			name string
			scs  []*Scenario
		}
		fams := []family{{"library and random", append(append([]*Scenario{}, lib...), UnmutatedRandom(cfg.RandomPerMix)...)}}
		if cfg.Enumerate {
			fams = append(fams, family{"enumeration, 3 transactions on 2 groups", Enumerate()}, family{"enumeration, 4 transactions on 2 groups", Enumerate4()})
		}
		if cfg.Wide {
			fams = append(fams, family{"enumeration, 3 transactions on 3 groups", Enumerate3x3()})
		}
		for _, fam := range fams {
			scs := fam.scs
			jobs := make([]job, len(scs))
			for i, sc := range scs {
				jobs[i] = job{sc, 0}
			}
			fmt.Fprintf(out, "unmutated model, %s: %d scenarios, crash of the origin %v, bound %d states per scenario\n", fam.name, len(jobs), cfg.Crash, cfg.MaxStates)
			for _, o := range runJobs(cfg, jobs, false) {
				rep.Scenarios++
				rep.States += o.States
				rep.Stuck += o.Stuck
				rep.LateWaits += o.LateWaits
				if o.Truncated {
					rep.Truncated++
				}
				if o.Violation != nil {
					rep.Violations++
					if rep.Counterexample == "" {
						var sc *Scenario
						for _, c := range scs {
							if c.Name == o.Scenario {
								sc = c
							}
						}
						rep.Counterexample = sc.Describe() + FormatTrace(sc, 0, o.Violation)
					}
				}
			}
			fmt.Fprintf(out, "unmutated model: %d scenarios, %d states, %d violations, %d stuck states, %d late waits, %d truncated explorations\n",
				rep.Scenarios, rep.States, rep.Violations, rep.Stuck, rep.LateWaits, rep.Truncated)
		}
		if rep.Counterexample != "" {
			fmt.Fprintf(out, "COUNTEREXAMPLE IN THE UNMUTATED MODEL:\n%s", rep.Counterexample)
		}
		if rep.Violations > 0 || rep.Stuck > 0 || rep.LateWaits > 0 || rep.Truncated > 0 {
			rep.Pass = false
		}
	}
	var ms []int
	for m := range MutantNames {
		if wantMutant == 0 || m == wantMutant {
			ms = append(ms, m)
		}
	}
	sort.Ints(ms)
	killed := 0
	for _, m := range ms {
		mr := runMutant(cfg, m, lib)
		rep.Mutants = append(rep.Mutants, mr)
		if mr.Killed {
			killed++
			fmt.Fprintf(out, "mutant %2d KILLED (%s): %s\n", m, mr.FoundBy, MutantNames[m])
			if trace {
				fmt.Fprintf(out, "%s", mr.ScenarioTx)
				for _, l := range mr.Trace {
					fmt.Fprintf(out, "%s\n", l)
				}
				if mr.Liveness != "" {
					fmt.Fprintf(out, "    liveness: %s\n", mr.Liveness)
				}
			}
		} else {
			rep.Pass = false
			fmt.Fprintf(out, "mutant %2d SURVIVED: %s (%d scenarios, %d states)\n", m, MutantNames[m], mr.Scenarios, mr.States)
		}
	}
	fmt.Fprintf(out, "mutants killed: %d of %d\n", killed, len(ms))
	if rep.Pass {
		fmt.Fprintln(out, "MODEL RESULT: pass (no counterexample in the unmutated model within the bound, every mutant killed)")
	} else {
		fmt.Fprintln(out, "MODEL RESULT: FAIL")
	}
	return rep
}

func runMutant(cfg Explore, m int, lib []*Scenario) MutantReport {
	mr := MutantReport{Mutant: m, Name: MutantNames[m]}
	try := func(scs []*Scenario, by string) bool {
		jobs := make([]job, len(scs))
		for i, sc := range scs {
			jobs[i] = job{sc, m}
		}
		outs := runJobs(cfg, jobs, true)
		for i, o := range outs {
			mr.Scenarios++
			mr.States += o.States
			if o.Truncated {
				mr.Truncated++
			}
			if m == M15LateGateWaits {
				if o.LateWaits > 0 && o.LateWaitUseless > 0 {
					mr.Killed = true
					mr.FoundBy = by
					mr.Scenario = scs[i].Name
					mr.ScenarioTx = scs[i].Describe()
					mr.Liveness = fmt.Sprintf("%d late gate wait(s) were granted after the holder committed, and %d of them ended in a failed check: the wait only delays the same failure (the unmutated model never waits)", o.LateWaits, o.LateWaitUseless)
					return true
				}
				continue
			}
			if o.Violation != nil {
				mr.Killed = true
				mr.FoundBy = by
				mr.Scenario = scs[i].Name
				mr.ScenarioTx = scs[i].Describe()
				for _, l := range strings.Split(strings.TrimRight(FormatTrace(scs[i], m, o.Violation), "\n"), "\n") {
					mr.Trace = append(mr.Trace, l)
				}
				mr.Trace = append(mr.Trace, "    => the union graph of the committed transactions has a dependency cycle")
				return true
			}
		}
		return false
	}
	if try(lib, "library") {
		return mr
	}
	// discovery: random scenarios of the shape that the mutant needs
	rng := rand.New(rand.NewSource(int64(1000 + m)))
	var batch []*Scenario
	for i := 0; i < cfg.Sample; i++ {
		batch = append(batch, RandomScenario(rng, m, i))
		if len(batch) == 200 {
			if try(batch, "discovery") {
				return mr
			}
			batch = nil
		}
	}
	if len(batch) > 0 {
		try(batch, "discovery")
	}
	return mr
}
