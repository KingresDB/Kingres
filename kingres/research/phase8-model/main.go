// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command phase8model exhaustively explores the model of the atomic visibility
// protocol (docs/design/phase8-atomic-visibility.md) and its mutants.
package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

func base(name string) Cfg {
	return Cfg{Name: name, NG: 2, ND: 2, W: 1, S: 1, MaxRounds: 3, GMask: 3}
}

// scenarios are the bounded configurations. Bounds are stated in README.md.
func scenarios() map[string]Cfg {
	m := map[string]Cfg{}
	add := func(name string, f func(c *Cfg)) {
		c := base(name)
		f(&c)
		m[name] = c
	}
	add("core", func(c *Cfg) { c.ND = 1 })
	add("c1", func(c *Cfg) { c.ND = 2 })
	add("ng3", func(c *Cfg) { c.NG, c.ND, c.GMask = 3, 1, 3 })
	add("failover", func(c *Cfg) { c.ND, c.Fails = 1, 1 })
	add("recgap", func(c *Cfg) { c.ND, c.RecGaps = 1, 1 })
	add("l3", func(c *Cfg) { c.L3, c.ND, c.LiteralXip = true, 1, true })
	add("freeze", func(c *Cfg) { c.ND, c.Freezes, c.F = 1, 1, 3 })
	add("retention", func(c *Cfg) { c.ND, c.R = 1, 8 })
	add("quiesce", func(c *Cfg) { c.ND, c.Fails, c.Quiesce = 1, 1, true })
	add("switch", func(c *Cfg) {
		c.NG, c.ND, c.GMask, c.Switch = 3, 1, 3, true
		c.PartsChoices, c.OriginMask, c.SwitchMask = []uint8{7}, 4, 4
	})
	add("switch2", func(c *Cfg) { c.ND, c.Switch = 1, true })
	add("anomaly", func(c *Cfg) { c.ND, c.Freezes, c.GFreeze, c.Quiesce = 1, 1, true, true })
	add("cap", func(c *Cfg) { c.ND, c.Caps = 1, 1 })
	add("promo2", func(c *Cfg) {
		c.ND, c.Fails, c.RecGaps = 1, 1, 1
		c.PartsChoices, c.OriginMask, c.FaultMask = []uint8{3}, 1, 2
	})
	add("promo", func(c *Cfg) {
		c.ND, c.Fails, c.RecGaps = 1, 1, 1
		c.PartsChoices, c.OriginMask, c.FaultMask = []uint8{3}, 1, 1
	})
	return m
}

// A mutant is run on the scenario that exposes it. Variant "R" is the protocol with the
// repairs of this model's findings (pending = every transaction invisible in the snapshot);
// variant "L" is the pending rule as the design text says (only transactions in xip).
// Some mutants are masked in R by a redundant rule; the table of README.md says which, and
// the combinations below show the masked rule is the only thing between them and a fracture.
type entry struct {
	name     string
	mut      []int
	scenario string
	live     bool // caught by "the statement can never run" instead of by a fracture
}

func matrix() []entry {
	var e []entry
	sc := map[int]string{
		1: "core", 2: "core", 3: "core", 4: "core", 5: "core", 6: "core", 7: "core", 8: "c1",
		9: "core", 10: "recgap", 11: "quiesce", 12: "c1", 13: "core", 14: "c1", 15: "failover",
		16: "failover", 17: "recgap", 18: "l3", 19: "retention", 20: "freeze", 21: "core",
		22: "switch", 23: "switch", 24: "anomaly", 25: "cap", 26: "promo",
		27: "retention", 28: "recgap", 29: "cap", 30: "core",
	}
	for m := 1; m <= 30; m++ {
		e = append(e, entry{name: fmt.Sprintf("m%d", m), mut: []int{m}, scenario: sc[m], live: m == 24})
	}
	// combinations that unmask a mutant hidden by a redundant rule of the protocol
	e = append(e,
		entry{name: "m7+m4", mut: []int{7, 4}, scenario: "core"},
		entry{name: "m16+m26", mut: []int{16, 26}, scenario: "promo2"},
		entry{name: "m11+m15", mut: []int{11, 15}, scenario: "failover"},
		entry{name: "m18+m6", mut: []int{18, 6}, scenario: "l3"},
	)
	return e
}

func run(c Cfg, limit int, trace bool) Result {
	t0 := time.Now()
	r := explore(&c, limit)
	status := "no violation"
	if r.Bad {
		status = "VIOLATION"
	}
	label := fmt.Sprint(c.Mutant)
	fmt.Printf("%-10s mutant %-4s: %-12s states=%d depth=%d ran=%v truncated=%v (%.1fs)\n",
		c.Name, label, status, r.States, r.Depth, r.Ran, r.Truncated, time.Since(t0).Seconds())
	if trace && r.Bad {
		for i, l := range r.Trace {
			fmt.Printf("  %2d  %s\n", i, l)
		}
	}
	return r
}

func apply(c *Cfg, muts []int) {
	defer func() {
		// m27..m30 are the findings F1 to F4 of the design as first written
		c.NoHorizon = c.NoHorizon || c.m(27)
		c.NoReadyAge = c.NoReadyAge || c.m(28)
		c.NoLiveReady = c.NoLiveReady || c.m(29)
		if c.m(30) {
			c.LiteralXip, c.XmaxBlind = true, true
		}
	}()
	for i, m := range muts {
		if i == 0 {
			c.Mutant = m
		} else {
			c.Mut |= 1 << uint(m)
		}
	}
}

func main() {
	scen := flag.String("scenario", "", "scenario name")
	mut := flag.String("mutant", "0", "mutant numbers, comma separated (0: the protocol)")
	limit := flag.Int("limit", 60000000, "stop after this many states (reported as truncated)")
	trace := flag.Bool("trace", false, "print the counterexample")
	all := flag.Bool("all", false, "run the protocol on every scenario and every mutant on its scenario")
	strict := flag.Bool("strict-ready", false, "use the strict readiness rule")
	nohor := flag.Bool("no-horizon", false, "retention without the snapshot horizon rule (the design as written)")
	texthor := flag.Bool("text-horizon", false, "retention exactly as the text: xid below the oldest xmin of the snapshots of the row's node")
	noage := flag.Bool("no-ready-age", false, "no wait after ready (the design as written)")
	nolive := flag.Bool("no-live-ready", false, "ready only under the snapshot (the design as written)")
	literal := flag.Bool("literal-xip", false, "pending only from xip (the design as written): variant L")
	blind := flag.Bool("xmax-blind", false, "with -literal-xip: in-progress xids are at or above the snapshot xmax")
	flag.Parse()
	sc := scenarios()
	set := func(c *Cfg) {
		c.StrictReady = *strict
		c.NoHorizon = *nohor
		c.TextHorizon = *texthor
		c.NoReadyAge = *noage
		c.NoLiveReady = *nolive
		c.LiteralXip = c.LiteralXip || *literal
		c.XmaxBlind = *blind
	}
	if !*all {
		c, ok := sc[*scen]
		if !ok {
			fmt.Fprintln(os.Stderr, "unknown scenario")
			os.Exit(2)
		}
		var ms []int
		for _, p := range strings.Split(*mut, ",") {
			n, _ := strconv.Atoi(p)
			ms = append(ms, n)
		}
		set(&c)
		apply(&c, ms)
		r := run(c, *limit, *trace)
		if r.Bad != (ms[0] != 0) {
			os.Exit(1)
		}
		return
	}
	failed := false
	names := []string{"core", "ng3", "failover", "recgap", "retention", "freeze", "quiesce", "switch", "switch2", "anomaly", "cap", "promo", "c1", "l3"}
	for _, n := range names {
		c := sc[n]
		set(&c)
		if n == "l3" {
			c.Mutant = 0
		}
		r := run(c, *limit, false)
		if r.Bad || r.Truncated {
			failed = true
		}
		if (n == "quiesce" || n == "anomaly") && !r.Ran {
			fmt.Println("  liveness: no run of the statement is reachable")
			failed = true
		}
	}
	for _, e := range matrix() {
		c := sc[e.scenario]
		set(&c)
		apply(&c, e.mut)
		r := run(c, *limit, strings.Contains(os.Getenv("TRACE"), "1"))
		caught := r.Bad
		if e.live {
			caught = !r.Ran
		}
		fmt.Printf("  RESULT %-8s %s on %s\n", e.name, map[bool]string{true: "caught", false: "NOT caught"}[caught], e.scenario)
	}
	if failed {
		os.Exit(1)
	}
}
