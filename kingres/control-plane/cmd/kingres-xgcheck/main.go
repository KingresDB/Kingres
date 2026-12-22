// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-xgcheck is the independent checker of issue 99 (SERIALIZABLE across shard groups): the exhaustive model of the design with its
// mutants (T0), the randomized anomaly checker (T3) and the tooling of the fault runs (T4). It is a developer tool, built on the machine that uses
// it, and is not packaged.
//
//	kingres-xgcheck selftest                         the checks of the checker itself (no cluster)
//	kingres-xgcheck model [flags]                    the exhaustive model and its mutants (no cluster)
//	kingres-xgcheck run -dsn ... [flags]             one seed of the workloads against a fresh cluster, then the verdict
//	kingres-xgcheck check -history FILE              the verdict on a history that an earlier run wrote
//	kingres-xgcheck faults-plan                      what the fault runs would do (nothing is started)
//
// Exit codes: 0 as expected, 1 anomalies where none were expected (or none where "-expect anomalies" asked for them), 2 usage or environment error.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/xgcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/xgmodel"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "selftest":
		os.Exit(cmdSelfTest())
	case "model":
		os.Exit(cmdModel(os.Args[2:]))
	case "run":
		os.Exit(cmdRun(os.Args[2:]))
	case "check":
		os.Exit(cmdCheck(os.Args[2:]))
	case "proxy":
		os.Exit(cmdProxy(os.Args[2:]))
	case "faults-plan":
		os.Exit(cmdFaultsPlan(os.Args[2:]))
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: kingres-xgcheck selftest | model | run | check | faults-plan   (see the header of main.go and kingres/bench/xgcheck/README.md)")
}

func cmdSelfTest() int {
	bad := 0
	for _, c := range xgcheck.SelfTest() {
		if c.Err != nil {
			bad++
			fmt.Printf("FAIL  %s\n      %v\n", c.Name, c.Err)
		} else {
			fmt.Printf("ok    %s\n", c.Name)
		}
	}
	if bad > 0 {
		fmt.Printf("%d self-test(s) failed\n", bad)
		return 1
	}
	fmt.Println("self-test: all passed")
	return 0
}

func cmdModel(args []string) int {
	fs := flag.NewFlagSet("model", flag.ExitOnError)
	cfg := xgmodel.DefaultExplore()
	only := fs.String("mutant", "", "run only this mutant (1..17); 0 or empty: the unmutated model and every mutant")
	enum := fs.Bool("enum", false, "also enumerate the programs of the small shapes (long); the curated scenarios always run")
	wide := fs.Bool("enum-wide", false, "also the enumeration of 3 transactions on 3 groups (the longest)")
	fs.IntVar(&cfg.MaxStates, "max-states", cfg.MaxStates, "state bound of one exploration")
	fs.IntVar(&cfg.Workers, "workers", cfg.Workers, "parallel explorations")
	fs.BoolVar(&cfg.Crash, "crash", cfg.Crash, "include a crash of the origin at every step")
	list := fs.Bool("list", false, "list the scenarios and the mutants and exit")
	trace := fs.Bool("trace", true, "print the counterexample trace of every mutant")
	jsonOut := fs.String("json", "", "write the report as JSON to this file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg.Enumerate = *enum
	cfg.Wide = *wide
	if *list {
		xgmodel.ListAll(os.Stdout)
		return 0
	}
	rep := xgmodel.RunAll(cfg, *only, os.Stdout, *trace)
	if *jsonOut != "" {
		b, _ := json.MarshalIndent(rep, "", " ")
		if err := os.WriteFile(*jsonOut, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	if rep.Pass {
		return 0
	}
	return 1
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	cfg := xgcheck.DefaultConfig()
	dsns := fs.String("dsn", "", "comma separated DSNs, one per node (cluster.sh dsn prints them)")
	fs.Int64Var(&cfg.Seed, "seed", cfg.Seed, "seed of the workload generator")
	fs.IntVar(&cfg.Workers, "workers", cfg.Workers, "concurrent sessions")
	fs.DurationVar(&cfg.Duration, "duration", cfg.Duration, "longest run time")
	fs.IntVar(&cfg.CrossTarget, "cross-target", 0, "stop after this many committed cross-group transactions (and the single-group target)")
	fs.IntVar(&cfg.SingleTarget, "single-target", 0, "stop after this many committed single-group transactions (and the cross-group target)")
	fs.IntVar(&cfg.ListKeys, "list-keys", cfg.ListKeys, "keys of the list-append table")
	fs.IntVar(&cfg.RegKeys, "reg-keys", cfg.RegKeys, "keys of the register table")
	fs.IntVar(&cfg.PredKeys, "pred-keys", cfg.PredKeys, "keys of the predicate table")
	fs.IntVar(&cfg.Pairs, "pairs", cfg.Pairs, "pairs of wallets of the bank-guard workload")
	fs.Float64Var(&cfg.CrossShare, "cross-share", cfg.CrossShare, "share of cross-group transactions")
	fs.Float64Var(&cfg.ObserverShare, "observer-share", cfg.ObserverShare, "share of read-only observers among the cross-group transactions")
	fs.Float64Var(&cfg.BankShare, "bank-share", cfg.BankShare, "share of bank-guard transactions")
	fs.IntVar(&cfg.PairRounds, "pair-rounds", cfg.PairRounds, "rounds of the issue-54 game")
	fs.IntVar(&cfg.PairWorkers, "pair-workers", cfg.PairWorkers, "concurrent pair games")
	fs.StringVar(&cfg.Hint, "hint", cfg.Hint, "SET LOCAL kingres_shard.cross_group = on: off | on | all | auto (on when the build has it)")
	fs.StringVar(&cfg.SetMode, "set-mode", "", "ALTER DATABASE SET kingres_shard.serializable_across_groups to this value on every node first")
	fs.DurationVar(&cfg.MoveEvery, "move-every", 0, "move a random bucket at this interval during the run (T5)")
	fs.IntVar(&cfg.MinCross, "min-cross", 0, "the run is INCOMPLETE unless it committed at least this many cross-group transactions (default: -cross-target)")
	fs.IntVar(&cfg.MinSingle, "min-single", 0, "the run is INCOMPLETE unless it committed at least this many single-group transactions (default: -single-target)")
	fs.Float64Var(&cfg.MaxIndetShare, "max-indeterminate-share", 0.001, "the run is INCOMPLETE when more than this share of the attempts stayed indeterminate")
	expectMode := fs.String("expect-mode", "", "the run is INCOMPLETE unless every node reports this mode (default: the value of -set-mode)")
	fs.BoolVar(&cfg.NoBound, "no-bound", false, "development run: do not require a bound")
	fs.BoolVar(&cfg.Plain, "plain", false, "T2: one plain PostgreSQL server without the extension (one -dsn): ordinary tables, no cross-group traffic")
	fs.IntVar(&cfg.LongHolders, "long-holders", 0, "sessions that keep a serializable transaction open for seconds, again and again (fills the SSI structures)")
	expect := fs.String("expect", "clean", "clean: exit 1 on any anomaly; anomalies: exit 1 when none is found (the sensitivity runs)")
	histOut := fs.String("history", "", "write the history as JSON to this file")
	repOut := fs.String("report", "", "write the text report to this file")
	faults := fs.String("faults", "", "fault schedule (see faults-plan); needs the owner go-ahead file")
	faultDir := fs.String("fault-script-dir", "", "directory of faults.sh (default: kingres/bench/xgcheck beside the binary source)")
	faultDry := fs.Bool("fault-dry", false, "print the fault actions instead of doing them (no go-ahead needed)")
	verbose := fs.Bool("v", false, "log progress")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dsns == "" {
		fmt.Fprintln(os.Stderr, "run: -dsn is required")
		return 2
	}
	cfg.DSNs = strings.Split(*dsns, ",")
	if *verbose {
		cfg.Log = func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
	}
	if *faults != "" {
		steps, err := xgcheck.ParseFaults(*faults)
		if err != nil {
			fmt.Fprintln(os.Stderr, "run:", err)
			return 2
		}
		n, err := xgcheck.NewFaultNemesis(steps, *faultDir, *faultDry, cfg.Log)
		if err != nil {
			fmt.Fprintln(os.Stderr, "run:", err)
			return 2
		}
		cfg.Nemesis = n
	}
	if cfg.MinCross == 0 {
		cfg.MinCross = cfg.CrossTarget
	}
	if cfg.MinSingle == 0 {
		cfg.MinSingle = cfg.SingleTarget
	}
	cfg.ExpectMode = *expectMode
	if cfg.ExpectMode == "" {
		cfg.ExpectMode = cfg.SetMode
	}
	if cfg.Plain {
		cfg.ExpectMode = "plain"
	}
	if *expect == "anomalies" {
		cfg.NoBound = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Duration+15*time.Minute)
	defer cancel()
	rep, err := xgcheck.Run(ctx, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "run:", err)
		return 2
	}
	text := rep.Text()
	fmt.Print(text)
	if *repOut != "" {
		_ = os.WriteFile(*repOut, []byte(text), 0o644)
	}
	if *histOut != "" {
		b, _ := json.Marshal(rep.History)
		if err := os.WriteFile(*histOut, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
	found := rep.Anomalies() > 0
	if len(rep.Incomplete) > 0 && (!found || *expect == "anomalies") {
		return 2
	}
	switch *expect {
	case "anomalies":
		if !found {
			fmt.Println("EXPECTED ANOMALIES BUT FOUND NONE (the checker is not sensitive enough in this run)")
			return 1
		}
		return 0
	default:
		if found {
			return 1
		}
		return 0
	}
}

func cmdCheck(args []string) int {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	file := fs.String("history", "", "a history written by run -history")
	if err := fs.Parse(args); err != nil || *file == "" {
		fmt.Fprintln(os.Stderr, "check: -history is required")
		return 2
	}
	b, err := os.ReadFile(*file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var h xgcheck.History
	if err := json.Unmarshal(b, &h); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	h.GroupOf = func(xgcheck.Table, int) int { return 0 }
	r := xgcheck.Check(&h)
	fmt.Print(r.Summary())
	for _, t := range r.CycleText {
		fmt.Println(t)
	}
	for _, f := range r.Findings {
		fmt.Println(f)
	}
	if r.Clean() {
		return 0
	}
	return 1
}

func cmdFaultsPlan(args []string) int {
	fs := flag.NewFlagSet("faults-plan", flag.ExitOnError)
	_ = fs.Parse(args)
	xgcheck.PrintFaultPlan(os.Stdout)
	return 0
}

func cmdProxy(args []string) int {
	fs := flag.NewFlagSet("proxy", flag.ExitOnError)
	listen := fs.String("listen", "", "address to listen on, for example 127.0.0.1:56600")
	target := fs.String("target", "", "address to forward to")
	ctl := fs.String("ctl", "", "control file: while it exists the proxy is cut")
	if err := fs.Parse(args); err != nil || *listen == "" || *target == "" || *ctl == "" {
		fmt.Fprintln(os.Stderr, "proxy: -listen, -target and -ctl are required")
		return 2
	}
	if err := xgcheck.RunProxy(context.Background(), *listen, *target, *ctl); err != nil {
		fmt.Fprintln(os.Stderr, "proxy:", err)
		return 2
	}
	return 0
}
