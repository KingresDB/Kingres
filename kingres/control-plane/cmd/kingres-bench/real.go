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
	"os/signal"
	"path"
	"strings"
	"syscall"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// The real forms of chaos-run and selftest (and selftest -trial): the order of
// a run is here, the cluster is not. They form a cluster through worldFor and
// the machine through trialFor, both nil in this build until the cluster glue
// (design 22, item G1: an adapter over the phase 8 harness) is wired; while
// they are nil the commands exit with code 3 and say so.

// worldFor forms the World of one PostgreSQL major under a campaign root.
var worldFor func(major int, root string, getenv func(string) string) (chaos.World, error)

// trialFor returns the machine of the trial under a campaign root.
var trialFor func(root string) (bench.TrialMachine, error)

// SystemsSmoker is implemented by a World that can also run the workload
// smoke of the self-test (W1, W2a, W4 and W6 on S1b, S3 and S4, 17.4); the
// self-test runs it first when it is there.
type SystemsSmoker interface {
	SmokeSystems(ctx context.Context, spec chaos.WorldSpec, out io.Writer) error
}

// OutsideWriteProber is implemented by a World whose watcher reads the real
// machine (not a simulation): the self-test then also runs the outside_write
// mutant, in which the run itself writes outside the budget file system and
// the watcher must stop it (the proof that the attributed check of design 5.3
// rule 2 still catches a write of the run's own).
type OutsideWriteProber interface {
	ReadsTheMachine() bool
}

// outsideWritePath is where the outside_write mutant writes: next to the budget
// root, not in it.
func outsideWritePath(root string) string {
	return path.Join(path.Dir(path.Clean(root)), "outside-write-mutant.bin")
}

// exitInconclusive: a run that is neither a pass nor a finding (beyond budget,
// stopped early, the final state not readable). The campaign lists it and does
// not count it as a pass.
const exitInconclusive = 4

type runSummary struct {
	Seed          uint64         `json:"seed"`
	Major         int            `json:"major"`
	Mutant        string         `json:"mutant,omitempty"`
	Status        string         `json:"status"`
	Class         string         `json:"class"`
	Why           string         `json:"why,omitempty"`
	Events        int            `json:"events"`
	Applied       int            `json:"applied"`
	Healed        int            `json:"healed"`
	AutoFailovers int            `json:"auto_failovers"`
	BeyondBudget  bool           `json:"beyond_budget"`
	Ops           map[string]int `json:"ops_by_type"`
	Violations    int            `json:"violations"`
	Kinds         []string       `json:"violation_kinds,omitempty"`
	// Decisions are the stops and warnings of the budget watcher during the run, with their reasons.
	Decisions []string `json:"watcher_decisions,omitempty"`
}

type realFlags struct {
	major   int
	root    string
	seed    uint64
	seedSet bool
	minutes float64
	scale   float64
	groups  int
	hist    string
	sched   string
	watch   time.Duration
}

func addRealFlags(fs *flag.FlagSet, f *realFlags, defMinutes float64) {
	fs.IntVar(&f.major, "major", 0, "PostgreSQL major, 18 or 19 (required)")
	fs.StringVar(&f.root, "root", "", "campaign root, the budget file system (required)")
	fs.Uint64Var(&f.seed, "seed", 0, "64-bit seed (required)")
	fs.Float64Var(&f.minutes, "minutes", defMinutes, "length of a run in minutes")
	fs.Float64Var(&f.scale, "scale", 1, "simulated milliseconds per real millisecond (1 for a real cluster; only a simulated world accepts more)")
	fs.IntVar(&f.groups, "groups", 3, "shard groups (three servers make three groups)")
	fs.DurationVar(&f.watch, "watch", bench.WatchInterval, "interval of the budget watcher (at most 500 ms)")
}

func (f *realFlags) check(fs *flag.FlagSet, name string, errw io.Writer, getenv func(string) string) bool {
	fs.Visit(func(x *flag.Flag) {
		if x.Name == "seed" {
			f.seedSet = true
		}
	})
	bad := func(format string, a ...any) bool {
		fmt.Fprintf(errw, "%s: %s\n", name, fmt.Sprintf(format, a...))
		return false
	}
	switch {
	case f.major != 18 && f.major != 19:
		return bad("-major is 18 or 19")
	case f.root == "" || !path.IsAbs(f.root):
		return bad("-root is an absolute path")
	case !f.seedSet:
		return bad("-seed is required: a run starts from a seed that is printed and recorded")
	case f.minutes <= 0 || f.minutes > 120:
		return bad("-minutes is in (0, 120]")
	case f.groups < 1 || f.groups > 3:
		return bad("-groups is 1 to 3 on Tier 0")
	case f.watch <= 0 || f.watch > bench.WatchInterval:
		return bad("-watch is at most %s", bench.WatchInterval)
	}
	env := map[string]string{}
	for _, k := range []string{"HOME", "TMPDIR", "XDG_CACHE_HOME", "GOCACHE", "GOTMPDIR", "KINGRES_TEST_ROOT", "PSQL_HISTORY"} {
		env[k] = getenv(k)
	}
	if err := bench.CheckEnv(env, f.root); err != nil {
		return bad("%v (start it through rig/launch.sh)", err)
	}
	return true
}

func (f *realFlags) runConfig(mutant string) chaos.RunConfig {
	c := chaos.DefaultRunConfig(chaos.WorldSpec{Major: f.major, Root: f.root, Seed: f.seed, Groups: f.groups},
		time.Duration(f.minutes*float64(time.Minute)/f.scale))
	c.Scale, c.WatchEvery, c.Mutant = f.scale, f.watch, mutant
	c.OutsidePath = outsideWritePath(f.root)
	return c
}

func writeFile(p string, write func(io.Writer) error) error {
	fh, err := os.Create(p)
	if err != nil {
		return err
	}
	err = write(fh)
	if cerr := fh.Close(); err == nil {
		err = cerr
	}
	return err
}

// execOne runs one run, writes its files and returns its summary.
func execOne(ctx context.Context, w chaos.World, f realFlags, mutant, hist, sched string) (*chaos.Outcome, runSummary, error) {
	o, err := chaos.Execute(ctx, w, f.runConfig(mutant))
	if err != nil {
		return nil, runSummary{}, err
	}
	if sched != "" {
		if err := writeFile(sched, func(w io.Writer) error {
			b, err := o.Schedule.JSON()
			if err == nil {
				_, err = w.Write(append(b, '\n'))
			}
			return err
		}); err != nil {
			return o, runSummary{}, err
		}
	}
	if hist != "" {
		if err := writeFile(hist, func(w io.Writer) error { return chaos.WriteHistory(w, o.History) }); err != nil {
			return o, runSummary{}, err
		}
	}
	class, why := o.Class()
	s := runSummary{Seed: f.seed, Major: f.major, Mutant: mutant, Status: o.Status, Class: class, Why: why, Events: len(o.Schedule.Events),
		Applied: o.Record.Applied, Healed: o.Record.Healed, AutoFailovers: o.Record.AutoFailovers, BeyondBudget: o.Check.Budget.Beyond,
		Ops: map[string]int{}, Violations: len(o.Check.Violations), Kinds: o.Check.Kinds()}
	for _, op := range o.History.Ops {
		s.Ops[string(op.Type)]++
	}
	for _, d := range o.Decisions {
		s.Decisions = append(s.Decisions, d.Action.String()+" "+d.Status+": "+d.Reason)
	}
	return o, s, nil
}

func notifyContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func cmdChaosRunReal(args []string, out, errw io.Writer, getenv func(string) string) int {
	fs := newFlags("chaos-run", errw)
	var f realFlags
	addRealFlags(fs, &f, 15)
	mutant := fs.String("mutant", "", "client-side defect the checker must report: "+chaos.MutantDropAppend+", "+chaos.MutantStaleRead+" or "+chaos.MutantOutsideWrite+" (a real machine only)")
	fs.StringVar(&f.hist, "history", "", "write the history file here (checked later with `check`)")
	fs.StringVar(&f.sched, "schedule", "", "write the schedule file here")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if !f.check(fs, "chaos-run", errw, getenv) {
		return exitUsage
	}
	w, err := worldFor(f.major, f.root, getenv)
	if err != nil {
		fmt.Fprintln(errw, "chaos-run:", err)
		return exitUsage
	}
	ctx, stop := notifyContext()
	defer stop()
	fmt.Fprintf(errw, "chaos-run: PostgreSQL %d, seed %d, %.1f minutes, root %s\n", f.major, f.seed, f.minutes, f.root)
	_, s, err := execOne(ctx, w, f, *mutant, f.hist, f.sched)
	if err != nil {
		fmt.Fprintln(errw, "chaos-run:", err)
		return exitUsage
	}
	b, _ := json.Marshal(s)
	fmt.Fprintln(out, string(b))
	return classExit(s.Class, errw, "chaos-run", s.Why)
}

func classExit(class string, errw io.Writer, name, why string) int {
	switch class {
	case "pass":
		return exitOK
	case "fail":
		fmt.Fprintf(errw, "%s: FINDING: %s\n", name, why)
		return exitFinding
	}
	fmt.Fprintf(errw, "%s: inconclusive: %s\n", name, why)
	return exitInconclusive
}

func cmdSelftestReal(args []string, out, errw io.Writer, getenv func(string) string) int {
	fs := newFlags("selftest", errw)
	var f realFlags
	addRealFlags(fs, &f, 5)
	mutMin := fs.Float64("mutant-minutes", 2, "length of each mutant run in minutes")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if !f.check(fs, "selftest", errw, getenv) {
		return exitUsage
	}
	w, err := worldFor(f.major, f.root, getenv)
	if err != nil {
		fmt.Fprintln(errw, "selftest:", err)
		return exitUsage
	}
	ctx, stop := notifyContext()
	defer stop()
	start := time.Now()
	if sm, ok := w.(SystemsSmoker); ok {
		fmt.Fprintln(errw, "selftest: the workload smoke on S1b, S3 and S4")
		if err := sm.SmokeSystems(ctx, chaos.WorldSpec{Major: f.major, Root: f.root, Seed: f.seed, Groups: f.groups}, out); err != nil {
			fmt.Fprintln(errw, "selftest: FAILED: the workload smoke:", err)
			return exitFinding
		}
	} else {
		fmt.Fprintln(errw, "selftest: this world has no workload smoke of S1b, S3 and S4; only the chaos run and the mutants are done")
	}
	failed := false
	emit := func(s runSummary) {
		b, _ := json.Marshal(s)
		fmt.Fprintln(out, string(b))
	}
	_, clean, err := execOne(ctx, w, f, "", "", "")
	if err != nil {
		fmt.Fprintln(errw, "selftest:", err)
		return exitUsage
	}
	emit(clean)
	if clean.Class != "pass" {
		fmt.Fprintf(errw, "selftest: FAILED: the correct run is %s: %s\n", clean.Class, clean.Why)
		failed = true
	}
	mf := f
	mf.minutes = *mutMin
	wants := map[string]string{chaos.MutantDropAppend: "C3/lost_write", chaos.MutantStaleRead: "HM/stale_read"}
	for _, m := range []string{chaos.MutantDropAppend, chaos.MutantStaleRead} {
		_, s, err := execOne(ctx, w, mf, m, "", "")
		if err != nil {
			fmt.Fprintln(errw, "selftest:", err)
			return exitUsage
		}
		emit(s)
		caught := false
		for _, k := range s.Kinds {
			caught = caught || k == wants[m]
		}
		if !caught {
			fmt.Fprintf(errw, "selftest: FAILED: the checker did not report the mutant %s as %s (it reported %v): the checker is broken, nothing else of the campaign means anything\n", m, wants[m], s.Kinds)
			failed = true
		}
	}
	if p, ok := w.(OutsideWriteProber); ok && p.ReadsTheMachine() {
		// The attributed outside-write check must still catch a write of the run's own.
		_, s, err := execOne(ctx, w, mf, chaos.MutantOutsideWrite, "", "")
		if err != nil {
			fmt.Fprintln(errw, "selftest:", err)
			return exitUsage
		}
		emit(s)
		if s.Status != "outside_write" {
			fmt.Fprintf(errw, "selftest: FAILED: the run wrote %d MB outside the budget file system and the watcher did not stop it with outside_write (status %s): the check of the watcher is broken\n", chaos.OutsideWriteBytes>>20, s.Status)
			failed = true
		}
	}
	if failed {
		return exitFinding
	}
	fmt.Fprintf(out, "selftest (PostgreSQL %d): ok in %s: the correct run passed and the mutants were caught\n", f.major, time.Since(start).Round(time.Second))
	return exitOK
}

func cmdTrial(args []string, out, errw io.Writer, getenv func(string) string) int {
	fs := newFlags("selftest -trial", errw)
	fs.Bool("trial", true, "the trial of the safety contract (design 19, step 3)")
	root := fs.String("root", "", "campaign root (required)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *root == "" || !path.IsAbs(*root) {
		fmt.Fprintln(errw, "selftest -trial: -root is an absolute path")
		return exitUsage
	}
	if strings.HasPrefix(path.Clean(*root), "/tmp") || strings.HasPrefix(path.Clean(*root), "/dev/shm") || strings.HasPrefix(path.Clean(*root), "/run") {
		fmt.Fprintln(errw, "selftest -trial: the root may not be below /tmp, /dev/shm or /run")
		return exitUsage
	}
	m, err := trialFor(*root)
	if err != nil {
		fmt.Fprintln(errw, "selftest -trial:", err)
		return exitUsage
	}
	ctx, stop := notifyContext()
	defer stop()
	rep, err := bench.RunTrial(ctx, m, bench.DefaultTrialOptions(), out)
	if err != nil {
		fmt.Fprintln(errw, "selftest -trial:", err)
		return exitUsage
	}
	if !rep.Pass() {
		fmt.Fprintln(errw, "selftest -trial: FAILED: the machine does not meet the safety contract; no run starts on it")
		return exitFinding
	}
	fmt.Fprintln(out, "selftest -trial: ok")
	return exitOK
}
