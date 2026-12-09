// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// The dry-run forms of chaos-run and selftest run the whole chain (generator,
// scheduler, clients, history, checker) against a simulated store. They start
// nothing and touch nothing outside the files named by their flags; the real
// forms need a rig and are not in this build.

type dryRunSummary struct {
	Seed       uint64 `json:"seed"`
	Mutant     bool   `json:"mutant"`
	Events     int    `json:"events"`
	Applied    int    `json:"applied"`
	Healed     int    `json:"healed"`
	Outages    int    `json:"outages"`
	OK         int    `json:"ops_ok"`
	Fail       int    `json:"ops_fail"`
	Info       int    `json:"ops_info"`
	Violations int    `json:"violations"`
}

func runDry(ctx context.Context, cfg chaos.DryRunConfig) (*chaos.DryRunResult, dryRunSummary, error) {
	r, err := chaos.DryRun(ctx, cfg)
	if err != nil {
		return nil, dryRunSummary{}, err
	}
	return r, dryRunSummary{Seed: cfg.Seed, Mutant: cfg.Mutant, Events: len(r.Schedule.Events), Applied: r.Record.Applied,
		Healed: r.Record.Healed, Outages: r.Outages, OK: r.Ops[chaos.OK], Fail: r.Ops[chaos.Fail], Info: r.Ops[chaos.Info],
		Violations: len(r.Check.Violations)}, nil
}

func cmdChaosRun(args []string, out, errw io.Writer, getenv func(string) string) int {
	if !wantsDryRun(args) {
		if worldFor == nil {
			return needsRig("chaos-run", errw)
		}
		return cmdChaosRunReal(args, out, errw, getenv)
	}
	fs := newFlags("chaos-run", errw)
	fs.Bool("dry-run", false, "run against a simulated store (the only form in this build)") // declared so that it parses and shows in the usage; wantsDryRun has already seen it
	seed := fs.Uint64("seed", 0, "64-bit seed (required)")
	minutes := fs.Float64("minutes", 10, "simulated length of the run in minutes")
	scale := fs.Float64("scale", 300, "simulated milliseconds per real millisecond")
	mutant := fs.Bool("mutant", false, "the simulated store serves old values; the checker must report it")
	hist := fs.String("history", "", "write the history file here (checked later with `check`)")
	sched := fs.String("schedule", "", "write the schedule file here")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	seedSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "seed" {
			seedSet = true
		}
	})
	return runDryOnce(seedSet, *seed, *minutes, *scale, *mutant, *hist, *sched, out, errw)
}

func runDryOnce(seedSet bool, seed uint64, minutes, scale float64, mutant bool, hist, sched string, out, errw io.Writer) int {
	if !seedSet {
		fmt.Fprintln(errw, "chaos-run: -seed is required: a run starts from a seed that is printed and recorded")
		return exitUsage
	}
	cfg := chaos.DryRunConfig{Seed: seed, VirtualMs: int64(minutes * 60 * 1000), Scale: scale, Groups: 3, Mutant: mutant}
	fmt.Fprintf(errw, "chaos-run (dry run): seed %d, %.1f simulated minutes, about %.1f s real\n", seed, minutes, minutes*60*1000/scale/1000)
	r, sum, err := runDry(context.Background(), cfg)
	if err != nil {
		fmt.Fprintln(errw, "chaos-run:", err)
		return exitUsage
	}
	if sched != "" {
		b, _ := r.Schedule.JSON()
		if err := os.WriteFile(sched, append(b, '\n'), 0o644); err != nil {
			fmt.Fprintln(errw, "chaos-run:", err)
			return exitUsage
		}
	}
	if hist != "" {
		f, err := os.Create(hist)
		if err != nil {
			fmt.Fprintln(errw, "chaos-run:", err)
			return exitUsage
		}
		err = chaos.WriteHistory(f, r.History)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			fmt.Fprintln(errw, "chaos-run:", err)
			return exitUsage
		}
	}
	b, _ := json.Marshal(sum)
	fmt.Fprintln(out, string(b))
	if sum.Violations > 0 {
		return exitFinding
	}
	return exitOK
}

func cmdSelftest(args []string, out, errw io.Writer, getenv func(string) string) int {
	if !wantsDryRun(args) {
		if wantsFlag(args, "trial") {
			if trialFor == nil {
				return needsRig("selftest -trial", errw)
			}
			return cmdTrial(args, out, errw, getenv)
		}
		if worldFor == nil {
			return needsRig("selftest", errw)
		}
		return cmdSelftestReal(args, out, errw, getenv)
	}
	fs := newFlags("selftest", errw)
	fs.Bool("dry-run", false, "run against a simulated store (the only form in this build)") // declared so that it parses and shows in the usage; wantsDryRun has already seen it
	seed := fs.Uint64("seed", 1, "seed of the two runs")
	minutes := fs.Float64("minutes", 5, "simulated length of each run in minutes")
	scale := fs.Float64("scale", 300, "simulated milliseconds per real millisecond")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	start := time.Now()
	cfg := chaos.DryRunConfig{Seed: *seed, VirtualMs: int64(*minutes * 60 * 1000), Scale: *scale, Groups: 3}
	_, clean, err := runDry(context.Background(), cfg)
	if err != nil {
		fmt.Fprintln(errw, "selftest:", err)
		return exitUsage
	}
	cfg.Mutant = true
	_, mut, err := runDry(context.Background(), cfg)
	if err != nil {
		fmt.Fprintln(errw, "selftest:", err)
		return exitUsage
	}
	for _, s := range []dryRunSummary{clean, mut} {
		b, _ := json.Marshal(s)
		fmt.Fprintln(out, string(b))
	}
	code := exitOK
	if clean.Violations != 0 {
		fmt.Fprintln(errw, "selftest: FAILED: the checker reported a violation on a correct simulated store")
		code = exitFinding
	}
	if mut.Violations == 0 {
		fmt.Fprintln(errw, "selftest: FAILED: the checker did not report the mutant (a store that serves old values)")
		code = exitFinding
	}
	if code == exitOK {
		fmt.Fprintf(out, "selftest (dry run): ok in %s: no violation on the correct store, %d on the mutant\n", time.Since(start).Round(time.Second), mut.Violations)
	}
	return code
}

// wantsFlag reports whether a boolean flag is among the arguments.
func wantsFlag(args []string, name string) bool {
	for _, a := range args {
		switch a {
		case "-" + name, "--" + name, "-" + name + "=true", "--" + name + "=true":
			return true
		}
	}
	return false
}

// wantsDryRun reports whether the arguments ask for the simulated form. The real
// forms have flags that this build does not know (the major, the campaign
// root), so they are told apart before the flags are parsed and answer that
// they need a rig.
func wantsDryRun(args []string) bool {
	for _, a := range args {
		switch a {
		case "-dry-run", "--dry-run", "-dry-run=true", "--dry-run=true":
			return true
		}
	}
	return false
}

func needsRig(cmd string, errw io.Writer) int {
	fmt.Fprintf(errw, "kingres-bench %s needs a rig and is not available in this build (use -dry-run for the simulated chain)\n", cmd)
	return exitNeedsRig
}
