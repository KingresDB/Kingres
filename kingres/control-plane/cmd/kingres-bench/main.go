// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-bench is the developer tool of phase 17: the benchmark and
// chaos harness. It is not packaged (it is built on the machine that uses it).
// This file holds the commands that need no run: they read and write files and
// print. The commands that start systems and loads (run, campaign, describe,
// gate, aa, clean, chaos replay, and selftest and chaos-run without -dry-run)
// need a rig and are listed as such.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// Exit codes: 0 success, 1 a finding (a violation, a refusal of a report),
// 2 a usage error or an input that cannot be read, 3 a command that needs a
// rig and is not available in this build.
const (
	exitOK       = 0
	exitFinding  = 1
	exitUsage    = 2
	exitNeedsRig = 3
)

func main() {
	wireCluster()
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv))
}

const usage = `kingres-bench: benchmark and chaos harness of phase 17

Commands that read files and print (no run needed):
  workloads                         the workloads W1 to W13
  budget                            the itemised disk budget of a Tier 0 run
  envcheck -root DIR                check the environment against the budget root
  plan -campaign FILE               validate a campaign and print its runs
  schedule -seed N -tier T ...      generate a chaos schedule file
  catalogue [-tier T]               the fault catalogue
  check -history FILE [-linearizable]  check a history file (C1 to C5, H-mono, per-key linearizability)
  gate -common F -instances F.json  the settings gate (H4), judged from what the collector read
  compare A.json B.json -noise F    compare two run descriptors
  report -campaign FILE -runs DIR   write summary.json and summary.md

Commands that read the failover workload W8 (against a system that already runs, kingres/bench/systems):
  failover-run -dsn D [-setup-dsn D] [-distributed] [-seconds N] [-history F] [-per-second F]   the register workload, then a read of every key
  m1 -history F -fault-unix-ns N -start-unix-ns N   the time to recover of one fault (design 12.7)
  wallet-run -dsn D [-setup-dsn D] [-distributed] [-wallets N] [-seconds N] -out DIR   the transfer workload W9 (issue 119): load, read back, invariant checks
  wallet-report -dir DIR -events F [-begin E] [-end E]   the windows before, during and after an event, and the recovery

Commands that run without a rig, against a simulated store:
  chaos-run -dry-run -seed N [-minutes M] [-mutant] [-history F] [-schedule F]
  selftest -dry-run [-seed N]

Commands that need a cluster (built; exit 3 when KINGRESD_BIN or the PostgreSQL installation of the major is not set):
  chaos-run -major 18|19 -root DIR -seed N [-minutes M] [-mutant NAME] [-history F] [-schedule F]
  selftest -major 18|19 -root DIR [-seed N] [-minutes M] [-mutant-minutes M]
  selftest -trial -root DIR         the trial of the safety contract of design 5.3
  exit codes of the two runs: 0 pass, 1 a finding, 2 refused or a bad call, 3 not available, 4 inconclusive

Commands that need a rig (not available in this build):
  describe run campaign aa clean chaos-replay
`

func run(args []string, out, errw io.Writer, getenv func(string) string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, usage)
		if len(args) == 0 {
			return exitUsage
		}
		return exitOK
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "workloads":
		return cmdWorkloads(out)
	case "budget":
		return cmdBudget(out, errw)
	case "envcheck":
		return cmdEnvcheck(rest, out, errw, getenv)
	case "plan":
		return cmdPlan(rest, out, errw)
	case "schedule":
		return cmdSchedule(rest, out, errw)
	case "catalogue":
		return cmdCatalogue(rest, out, errw)
	case "check":
		return cmdCheck(rest, out, errw)
	case "compare":
		return cmdCompare(rest, out, errw)
	case "report":
		return cmdReport(rest, out, errw)
	case "failover-run":
		return cmdFailoverRun(rest, out, errw)
	case "campaign-report":
		return cmdCampaignReport(rest, out, errw)
	case "wallet-run":
		return cmdWalletRun(rest, out, errw)
	case "wallet-report":
		return cmdWalletReport(rest, out, errw)
	case "m1":
		return cmdM1(rest, out, errw)
	case "gate":
		if len(rest) == 0 {
			fmt.Fprintf(errw, "kingres-bench gate needs a rig and is not available in this build without -instances\n")
			return exitNeedsRig
		}
		return cmdGate(rest, out, errw)
	case "chaos-run":
		return cmdChaosRun(rest, out, errw, getenv)
	case "selftest":
		return cmdSelftest(rest, out, errw, getenv)
	case "describe", "run", "campaign", "aa", "clean", "chaos-replay":
		fmt.Fprintf(errw, "kingres-bench %s needs a rig and is not available in this build\n", cmd)
		return exitNeedsRig
	}
	fmt.Fprintf(errw, "unknown command %q\n\n%s", cmd, usage)
	return exitUsage
}

func newFlags(name string, errw io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(errw)
	return fs
}

func cmdWorkloads(out io.Writer) int {
	for _, w := range bench.Workloads {
		var sys []string
		for _, s := range w.Systems {
			sys = append(sys, string(s))
		}
		var sz []string
		for _, s := range w.Sizes {
			sz = append(sz, string(s))
		}
		fmt.Fprintf(out, "%-4s P%d  %-8s  sizes %-12s  systems %-18s  %s\n", w.ID, w.Priority, w.Runner, strings.Join(sz, ","), strings.Join(sys, ","), w.Name)
	}
	return exitOK
}

func cmdBudget(out, errw io.Writer) int {
	table, total, err := bench.CheckBudget(bench.Tier0Budget(), bench.BudgetBytes)
	for _, it := range table {
		fmt.Fprintf(out, "%-45s %5d MB\n", it.Name, it.TotalMB)
	}
	fmt.Fprintf(out, "%-45s %5d MB (limit %d MB)\n", "sum", total, bench.BudgetLimitMB(bench.BudgetBytes))
	if err != nil {
		fmt.Fprintln(errw, err)
		return exitFinding
	}
	return exitOK
}

func cmdEnvcheck(args []string, out, errw io.Writer, getenv func(string) string) int {
	fs := newFlags("envcheck", errw)
	root := fs.String("root", "", "mount point of the budget file system")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *root == "" {
		fmt.Fprintln(errw, "envcheck: -root is required")
		return exitUsage
	}
	env := map[string]string{}
	for _, k := range []string{"HOME", "TMPDIR", "XDG_CACHE_HOME", "GOCACHE", "GOTMPDIR", "PSQL_HISTORY", "KINGRES_TEST_ROOT"} {
		env[k] = getenv(k)
	}
	if err := bench.CheckEnv(env, *root); err != nil {
		fmt.Fprintln(errw, err)
		return exitFinding
	}
	fmt.Fprintln(out, "environment is inside the budget")
	return exitOK
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func cmdPlan(args []string, out, errw io.Writer) int {
	fs := newFlags("plan", errw)
	file := fs.String("campaign", "", "campaign file (JSON)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	var c bench.Campaign
	if err := readJSON(*file, &c); err != nil {
		fmt.Fprintln(errw, "plan:", err)
		return exitUsage
	}
	runs, err := bench.Plan(&c)
	if err != nil {
		fmt.Fprintln(errw, "plan:", err)
		return exitFinding
	}
	for _, r := range runs {
		fmt.Fprintf(out, "%s seed=%d\n", r.RunID(c.ID), r.Seed)
	}
	fmt.Fprintf(out, "%d runs\n", len(runs))
	return exitOK
}

func tierOf(s string) (bench.Tier, bool) {
	switch s {
	case "tier0":
		return bench.Tier0Rig, true
	case "tier1":
		return bench.Tier1Rig, true
	}
	return "", false
}

func cmdSchedule(args []string, out, errw io.Writer) int {
	fs := newFlags("schedule", errw)
	seed := fs.Uint64("seed", 0, "64-bit seed (required, printed first)")
	tier := fs.String("tier", "tier1", "tier0 or tier1")
	hours := fs.Float64("hours", 4, "length of the run in hours")
	groups := fs.Int("groups", 3, "number of groups")
	trig := fs.Int("triggered-percent", 0, "share of events fired by a bucket move phase")
	comp := fs.Int("compound-percent", 0, "share of events that start while the previous is applied")
	phases := fs.String("move-phases", "", "comma-separated bucket move phases for triggered events")
	nem := fs.String("nemeses", "", "comma-separated nemesis ids (default: all allowed on the tier)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	seedSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "seed" {
			seedSet = true
		}
	})
	if !seedSet {
		fmt.Fprintln(errw, "schedule: -seed is required: a run starts from a seed that is printed and recorded")
		return exitUsage
	}
	t, ok := tierOf(*tier)
	if !ok {
		fmt.Fprintln(errw, "schedule: -tier is tier0 or tier1")
		return exitUsage
	}
	p := chaos.DefaultParams(*seed, t, int64(*hours*3600*1000), *groups)
	p.TriggeredPercent, p.CompoundPercent = *trig, *comp
	if *phases != "" {
		p.MovePhases = strings.Split(*phases, ",")
	}
	if *nem != "" {
		for _, n := range strings.Split(*nem, ",") {
			p.Nemeses = append(p.Nemeses, chaos.NemesisID(strings.TrimSpace(n)))
		}
	}
	s, err := chaos.Generate(p)
	if err != nil {
		fmt.Fprintln(errw, err)
		return exitFinding
	}
	b, _ := s.JSON()
	fmt.Fprintln(out, string(b))
	return exitOK
}

func cmdCatalogue(args []string, out, errw io.Writer) int {
	fs := newFlags("catalogue", errw)
	tier := fs.String("tier", "", "show only the faults allowed on tier0 or tier1")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	list := chaos.Catalogue
	if *tier != "" {
		t, ok := tierOf(*tier)
		if !ok {
			fmt.Fprintln(errw, "catalogue: -tier is tier0 or tier1")
			return exitUsage
		}
		list = chaos.ForTier(t)
	}
	for _, s := range list {
		var m []string
		for _, x := range s.Mechanisms {
			m = append(m, string(x))
		}
		fmt.Fprintf(out, "%-4s %-34s mechanisms %-6s tier0 %-8q  %s\n", s.ID, s.Name, strings.Join(m, ","), s.Tier0, s.RealRig)
	}
	return exitOK
}

func cmdCheck(args []string, out, errw io.Writer) int {
	fs := newFlags("check", errw)
	file := fs.String("history", "", "history file (JSON lines)")
	clockMs := fs.Float64("clock-error-ms", 1, "maximum clock error of the rig, in ms")
	lin := fs.Bool("linearizable", false, "also check per-key linearizability of H-mono (design 13.2)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	f, err := os.Open(*file)
	if err != nil {
		fmt.Fprintln(errw, "check:", err)
		return exitUsage
	}
	defer f.Close()
	h, err := chaos.ReadHistory(f)
	if err != nil {
		fmt.Fprintln(errw, "check:", err)
		return exitUsage
	}
	r, err := chaos.Check(h, chaos.Config{ClockErrorNs: int64(*clockMs * 1e6), Linearizable: *lin})
	if err != nil {
		fmt.Fprintln(errw, "check:", err)
		return exitUsage
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	fmt.Fprintln(out, string(b))
	undecided := 0
	for _, v := range r.Violations {
		if v.Kind == "linearizability_undecided" {
			undecided++
		}
	}
	switch {
	case undecided < len(r.Violations):
		return exitFinding
	case undecided > 0: // the search of a key ran out of states: no violation found, none ruled out; listed, not a pass
		fmt.Fprintln(errw, "check: inconclusive (the linearizability search ran out of states)")
		return exitInconclusive
	}
	return exitOK
}

func loadDescriptor(path string) (*bench.Descriptor, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return bench.ParseDescriptor(b)
}

func cmdCompare(args []string, out, errw io.Writer) int {
	fs := newFlags("compare", errw)
	vary := fs.String("vary", "", "the one component allowed to differ: build, pg_major, setting or system")
	noise := fs.Float64("noise", -1, "A/A noise bound of the rig and workload class as a fraction; omit if not qualified")
	if err := fs.Parse(reorder(args)); err != nil {
		return exitUsage
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(errw, "compare: two run.json files are required")
		return exitUsage
	}
	a, err := loadDescriptor(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(errw, "compare:", err)
		return exitUsage
	}
	b, err := loadDescriptor(fs.Arg(1))
	if err != nil {
		fmt.Fprintln(errw, "compare:", err)
		return exitUsage
	}
	v, err := bench.CompareRuns(a, b, bench.Declared(*vary), *noise, *noise >= 0)
	if err != nil {
		// No figure is printed for a pair that is not comparable.
		fmt.Fprintln(errw, err)
		return exitFinding
	}
	sa, _ := summaryOf(a)
	sb, _ := summaryOf(b)
	fmt.Fprintln(out, bench.VerdictText(a.RunID, sa, b.RunID, sb, v))
	return exitOK
}

// reorder moves flags in front of positional arguments so that
// "compare a.json b.json -noise 0.02" works with the standard flag package.
func reorder(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		if strings.HasPrefix(args[i], "-") {
			flags = append(flags, args[i])
			if !strings.Contains(args[i], "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				flags = append(flags, args[i])
			}
		} else {
			pos = append(pos, args[i])
		}
	}
	return append(flags, pos...)
}

func summaryOf(d *bench.Descriptor) (bench.Summary, error) {
	v := make([]float64, 0, len(d.Repetitions))
	for _, r := range d.Repetitions {
		v = append(v, r.Throughput)
	}
	return bench.Summarize(v)
}

func cmdReport(args []string, out, errw io.Writer) int {
	fs := newFlags("report", errw)
	cfile := fs.String("campaign", "", "campaign file (JSON)")
	runs := fs.String("runs", "", "directory with one run.json per run (searched recursively)")
	publish := fs.Bool("publish", false, "refuse anything that may not be published")
	outDir := fs.String("out", "", "directory for summary.json and summary.md (default: print summary.md)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	var c bench.Campaign
	if err := readJSON(*cfile, &c); err != nil {
		fmt.Fprintln(errw, "report:", err)
		return exitUsage
	}
	var descs []*bench.Descriptor
	var paths []string
	err := filepath.WalkDir(*runs, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && d.Name() == "run.json" {
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(errw, "report:", err)
		return exitUsage
	}
	sort.Strings(paths)
	for _, p := range paths {
		d, err := loadDescriptor(p)
		if err != nil {
			fmt.Fprintf(errw, "report: %s: %v\n", p, err)
			return exitUsage
		}
		descs = append(descs, d)
	}
	sum, md, err := bench.Generate(bench.ReportInput{Campaign: &c, Runs: descs, Publish: *publish})
	if err != nil {
		fmt.Fprintln(errw, err)
		return exitFinding
	}
	if *outDir == "" {
		fmt.Fprint(out, md)
		return exitOK
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintln(errw, "report:", err)
		return exitUsage
	}
	js, _ := sum.JSON()
	if err := os.WriteFile(filepath.Join(*outDir, "summary.json"), js, 0o644); err != nil {
		fmt.Fprintln(errw, "report:", err)
		return exitUsage
	}
	if err := os.WriteFile(filepath.Join(*outDir, "summary.md"), []byte(md), 0o644); err != nil {
		fmt.Fprintln(errw, "report:", err)
		return exitUsage
	}
	fmt.Fprintf(out, "wrote %s and %s\n", filepath.Join(*outDir, "summary.json"), filepath.Join(*outDir, "summary.md"))
	return exitOK
}

// cmdGate judges the settings gate (H4) offline from files that the rig's
// collector wrote: the common settings file, one JSON array of what each
// instance reported, and optionally the allowed differences with reasons.
func cmdGate(args []string, out, errw io.Writer) int {
	fs := newFlags("gate", errw)
	common := fs.String("common", "", "pg-common.conf")
	insts := fs.String("instances", "", "JSON array of the settings read from each instance")
	allow := fs.String("allow", "", "JSON array of {setting, reason}: the differences that are allowed")
	clients := fs.Int("clients", 0, "clients one instance must hold (max_connections check)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *common == "" || *insts == "" {
		fmt.Fprintln(errw, "gate: -common and -instances are required")
		return exitUsage
	}
	ct, err := os.ReadFile(*common)
	if err != nil {
		fmt.Fprintln(errw, "gate:", err)
		return exitUsage
	}
	cm, err := bench.ParseCommonConf(string(ct))
	if err != nil {
		fmt.Fprintln(errw, "gate:", err)
		return exitUsage
	}
	var is []bench.InstanceSettings
	if err := readJSON(*insts, &is); err != nil {
		fmt.Fprintln(errw, "gate:", err)
		return exitUsage
	}
	var al []bench.GateAllow
	if *allow != "" {
		if err := readJSON(*allow, &al); err != nil {
			fmt.Fprintln(errw, "gate:", err)
			return exitUsage
		}
	}
	g := bench.Gate(cm, is, al, *clients)
	b, _ := json.MarshalIndent(g, "", "  ")
	fmt.Fprintln(out, string(b))
	if g.Err() != nil {
		return exitFinding
	}
	return exitOK
}
