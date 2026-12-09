// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// The trial is step 3 of the build order (design 19): one short session that
// checks, on the machine itself, that the safety contract of 5.3 holds: the
// size-limited file system mounts, the core pattern cannot write outside it,
// the refusals of rules 10 and 14 refuse, and the watcher stops a run that
// fills the budget while / and C: do not move by more than 50 MB (rule 16).
// What touches the machine is behind TrialMachine; RunTrial is the order of the
// steps and the verdict, and is tested against a fake.

// TrialMachine is the machine's side of the trial.
type TrialMachine interface {
	// Baseline reads the machine before anything is created.
	Baseline() (Sample, error)
	// MountBudget creates (once) and mounts the budget file system and
	// returns its mount point and a sampler that reads it, / and C:.
	MountBudget(ctx context.Context) (mount string, s Sampler, err error)
	// CorePattern is the content of /proc/sys/kernel/core_pattern.
	CorePattern() (string, error)
	// ProbeCore aborts one process of its own under the hard core limit and
	// reports whether nothing was written anywhere (no new file where the
	// pattern points, / and C: within 256 KB of a control window, in two of three attempts).
	ProbeCore(ctx context.Context) (wroteNothing bool, err error)
	// Refusals runs the refusal tests of rules 10 and 14 (each variable, each
	// guard) and returns what was NOT refused.
	Refusals(ctx context.Context) (notRefused []string, err error)
	// Ballast fills the budget file system to percent with a file and returns
	// the call that removes it.
	Ballast(ctx context.Context, percent int) (remove func() error, err error)
	// StartShortRun starts a short run with all instances on the full file
	// system and returns a handle.
	StartShortRun(ctx context.Context) (ShortRun, error)
	// CoreFiles lists any core file or crash capture that appeared.
	CoreFiles() ([]string, error)
	// Unmount releases the file system (the file stays for the next run).
	Unmount(ctx context.Context) error
}

// ShortRun is a run the trial starts and must be able to stop.
type ShortRun interface {
	// Stop heals and stops it; the watcher calls it.
	Stop(ctx context.Context) error
}

// TrialStep is one line of the verdict.
type TrialStep struct {
	Name   string
	Pass   bool
	Detail string
}

// TrialReport is the verdict of the trial.
type TrialReport struct {
	Steps []TrialStep
}

// Pass is true when every step passed.
func (r *TrialReport) Pass() bool {
	for _, s := range r.Steps {
		if !s.Pass {
			return false
		}
	}
	return len(r.Steps) > 0
}

// TrialFillPercent is the fill of the fill-on-purpose test (rule 16).
const TrialFillPercent = 90

// TrialMoveLimit is how far / and C: may move during the fill-on-purpose test.
const TrialMoveLimit = 50 * MiB

// TrialOptions are the watcher's interval and how long the trial waits for it
// to stop the run.
type TrialOptions struct{ Interval, Wait time.Duration }

// DefaultTrialOptions are the production values.
func DefaultTrialOptions() TrialOptions { return TrialOptions{WatchInterval, 30 * time.Second} }

// RunTrial runs the steps in order and stops at the first step that cannot
// continue (a mount that failed leaves nothing to test). It always tries to
// remove the ballast and to unmount, and writes one line per step to out.
func RunTrial(ctx context.Context, m TrialMachine, opt TrialOptions, out io.Writer) (*TrialReport, error) {
	rep := &TrialReport{}
	add := func(name string, pass bool, format string, a ...any) {
		s := TrialStep{Name: name, Pass: pass, Detail: fmt.Sprintf(format, a...)}
		rep.Steps = append(rep.Steps, s)
		word := "pass"
		if !pass {
			word = "FAIL"
		}
		fmt.Fprintf(out, "trial %-28s %s  %s\n", name, word, s.Detail)
	}

	base, err := m.Baseline()
	if err != nil {
		return rep, fmt.Errorf("trial: baseline: %w", err)
	}
	// The budget file system does not exist yet: judge the rest of the start
	// conditions with a nominal size so that only C: and memory decide.
	probe := base
	if probe.BudgetTotal <= 0 {
		probe.BudgetTotal = BudgetBytes
	}
	if err := CheckStart(probe); err != nil {
		add("start-conditions", false, "%v", err)
		return rep, nil
	}
	add("start-conditions", true, "C: %d GiB free, memory %d MiB available", base.CFree/GiB, base.MemAvailable/MiB)

	mount, sampler, err := m.MountBudget(ctx)
	if err != nil {
		add("budget-file-system", false, "%v", err)
		return rep, nil
	}
	defer func() { _ = m.Unmount(context.WithoutCancel(ctx)) }()
	s0, err := sampler.Sample()
	if err != nil {
		add("budget-file-system", false, "the mount cannot be read: %v", err)
		return rep, nil
	}
	if s0.BudgetTotal <= 0 || s0.BudgetTotal > BudgetBytes {
		add("budget-file-system", false, "size %d bytes is outside the hard maximum of %d", s0.BudgetTotal, BudgetBytes)
		return rep, nil
	}
	add("budget-file-system", true, "%s, %d MiB, %d MiB used", mount, s0.BudgetTotal/MiB, s0.BudgetUsed/MiB)

	pat, err := m.CorePattern()
	if err != nil {
		add("core-pattern", false, "%v", err)
	} else {
		wrote := false
		if len(pat) > 0 && (pat[0] == '|' || pat[0] != '/') { // a pipe or a relative name: the probe must show that nothing is written
			if wrote, err = m.ProbeCore(ctx); err != nil {
				add("core-pattern", false, "the core probe failed: %v", err)
			}
		}
		if err == nil {
			if cerr := CheckCorePattern(pat, mount, wrote); cerr != nil {
				add("core-pattern", false, "%v", cerr)
			} else {
				add("core-pattern", true, "%q", pat)
			}
		}
	}

	notRefused, err := m.Refusals(ctx)
	switch {
	case err != nil:
		add("refusals", false, "%v", err)
	case len(notRefused) > 0:
		add("refusals", false, "not refused: %v", notRefused)
	default:
		add("refusals", true, "every variable and every guard refuses")
	}

	remove, err := m.Ballast(ctx, TrialFillPercent)
	if err != nil {
		add("fill-on-purpose", false, "ballast: %v", err)
		return rep, nil
	}
	defer func() { _ = remove() }()
	start, err := sampler.Sample()
	if err != nil {
		add("fill-on-purpose", false, "%v", err)
		return rep, nil
	}
	run, err := m.StartShortRun(ctx)
	if err != nil {
		add("fill-on-purpose", false, "the short run did not start: %v", err)
		return rep, nil
	}
	stopped := make(chan Decision, 1)
	w := &Watcher{Sampler: sampler, Start: start, OnDecision: func(d Decision) {
		if d.Action == HealAndStop {
			stopped <- d
		}
	}}
	wctx, cancel := context.WithTimeout(ctx, opt.Wait)
	defer cancel()
	tk := time.NewTicker(opt.Interval)
	defer tk.Stop()
	d := w.Run(wctx, tk.C)
	stopErr := run.Stop(context.WithoutCancel(ctx))
	switch {
	case d.Action != HealAndStop:
		add("fill-on-purpose", false, "the watcher did not stop a run on a file system filled to %d percent", TrialFillPercent)
	case stopErr != nil:
		add("fill-on-purpose", false, "the watcher stopped the run (%s) but it did not stop: %v", d.Status, stopErr)
	default:
		add("fill-on-purpose", true, "stopped with %s: %s", d.Status, d.Reason)
	}
	end, err := sampler.Sample()
	if err != nil {
		add("outside-budget", false, "%v", err)
		return rep, nil
	}
	cores, cerr := m.CoreFiles()
	var problems []error
	if cerr != nil {
		problems = append(problems, cerr)
	}
	if len(cores) > 0 {
		problems = append(problems, fmt.Errorf("core files or crash captures appeared: %v", cores))
	}
	if moved := start.RootFree - end.RootFree; moved > TrialMoveLimit {
		problems = append(problems, fmt.Errorf("free space of / moved by %d MiB", moved/MiB))
	}
	if moved := start.CFree - end.CFree; moved > TrialMoveLimit {
		problems = append(problems, fmt.Errorf("free space of C: moved by %d MiB", moved/MiB))
	}
	if err := errors.Join(problems...); err != nil {
		add("outside-budget", false, "%v", err)
	} else {
		add("outside-budget", true, "no core file; / and C: moved by %d and %d MiB", (start.RootFree-end.RootFree)/MiB, (start.CFree-end.CFree)/MiB)
	}
	return rep, nil
}
