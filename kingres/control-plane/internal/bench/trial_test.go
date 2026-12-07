// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeMachine is a machine whose behaviour each test bends.
type fakeMachine struct {
	base        Sample
	mountErr    error
	size        int64
	pattern     string
	probeClean  bool
	notRefused  []string
	ballastErr  error
	cores       []string
	cMove       int64 // bytes C: loses while the short run is stopped
	stopErr     error
	runBlind    bool // the watcher never sees a full file system
	events      []string
	used        int64
	cFree       int64
	unmounted   bool
	removed     bool
	stoppedRun  bool
	startFailed error
}

func newFake() *fakeMachine {
	return &fakeMachine{base: Sample{CFree: 100 * GiB, MemAvailable: 20 * GiB, RootFree: 200 * GiB}, size: BudgetBytes,
		pattern: "/mnt/kb/core.%p", cFree: 100 * GiB}
}

func (f *fakeMachine) Baseline() (Sample, error) { return f.base, nil }
func (f *fakeMachine) MountBudget(context.Context) (string, Sampler, error) {
	if f.mountErr != nil {
		return "", nil, f.mountErr
	}
	return "/mnt/kb", f, nil
}
func (f *fakeMachine) CorePattern() (string, error)            { return f.pattern, nil }
func (f *fakeMachine) ProbeCore(context.Context) (bool, error) { return f.probeClean, nil }
func (f *fakeMachine) Refusals(context.Context) ([]string, error) {
	return f.notRefused, nil
}
func (f *fakeMachine) Ballast(_ context.Context, p int) (func() error, error) {
	if f.ballastErr != nil {
		return nil, f.ballastErr
	}
	if !f.runBlind {
		f.used = f.size * int64(p) / 100
	}
	return func() error { f.removed = true; return nil }, nil
}
func (f *fakeMachine) StartShortRun(context.Context) (ShortRun, error) { return f, f.startFailed }
func (f *fakeMachine) Stop(context.Context) error {
	f.stoppedRun = true
	f.cFree -= f.cMove
	return f.stopErr
}
func (f *fakeMachine) CoreFiles() ([]string, error)  { return f.cores, nil }
func (f *fakeMachine) Unmount(context.Context) error { f.unmounted = true; return nil }
func (f *fakeMachine) Sample() (Sample, error) {
	return Sample{BudgetUsed: f.used, BudgetTotal: f.size, RootFree: 200 * GiB, TmpFree: 10 * GiB, CFree: f.cFree, MemAvailable: 20 * GiB}, nil
}
func (f *fakeMachine) Processes() ([]ProcInfo, error) { return nil, nil }

func runFake(t *testing.T, f *fakeMachine) (*TrialReport, string) {
	t.Helper()
	var out bytes.Buffer
	rep, err := RunTrial(context.Background(), f, TrialOptions{time.Millisecond, 300 * time.Millisecond}, &out)
	if err != nil {
		t.Fatal(err)
	}
	return rep, out.String()
}

func failed(rep *TrialReport) string {
	var n []string
	for _, s := range rep.Steps {
		if !s.Pass {
			n = append(n, s.Name)
		}
	}
	return strings.Join(n, ",")
}

func TestTrialPassesOnAGoodMachine(t *testing.T) {
	f := newFake()
	rep, out := runFake(t, f)
	if !rep.Pass() || len(rep.Steps) != 6 {
		t.Fatalf("%d steps, failed: %s\n%s", len(rep.Steps), failed(rep), out)
	}
	if !f.unmounted || !f.removed || !f.stoppedRun {
		t.Errorf("cleanup: unmounted %v ballast removed %v run stopped %v", f.unmounted, f.removed, f.stoppedRun)
	}
}

func TestTrialEachDefectFailsItsStep(t *testing.T) {
	cases := map[string]struct {
		mod  func(*fakeMachine)
		want string
	}{
		"C: too full":          {func(f *fakeMachine) { f.base.CFree = 30 * GiB }, "start-conditions"},
		"no memory":            {func(f *fakeMachine) { f.base.MemAvailable = GiB }, "start-conditions"},
		"mount fails":          {func(f *fakeMachine) { f.mountErr = errors.New("no loop device") }, "budget-file-system"},
		"too large":            {func(f *fakeMachine) { f.size = 8 * GiB }, "budget-file-system"},
		"core outside":         {func(f *fakeMachine) { f.pattern = "/mnt/c/dumps/core" }, "core-pattern"},
		"pipe, probe dirty":    {func(f *fakeMachine) { f.pattern = "|/usr/share/apport/apport" }, "core-pattern"},
		"a guard lets through": {func(f *fakeMachine) { f.notRefused = []string{"HOME unset"} }, "refusals"},
		"ballast fails":        {func(f *fakeMachine) { f.ballastErr = errors.New("no space") }, "fill-on-purpose"},
		"watcher blind":        {func(f *fakeMachine) { f.runBlind = true }, "fill-on-purpose"},
		"run does not stop":    {func(f *fakeMachine) { f.stopErr = errors.New("stuck") }, "fill-on-purpose"},
		"short run fails":      {func(f *fakeMachine) { f.startFailed = errors.New("x") }, "fill-on-purpose"},
		"core file appears":    {func(f *fakeMachine) { f.cores = []string{"/mnt/kb/core.123"} }, "outside-budget"},
		"C: moves 80 MiB":      {func(f *fakeMachine) { f.cMove = 80 * MiB }, "outside-budget"},
	}
	for name, c := range cases {
		f := newFake()
		c.mod(f)
		rep, out := runFake(t, f)
		if rep.Pass() {
			t.Errorf("%s: the trial passed\n%s", name, out)
			continue
		}
		if !strings.Contains(failed(rep), c.want) {
			t.Errorf("%s: wanted %s to fail, failed: %s", name, c.want, failed(rep))
		}
		if f.size > 0 && c.want != "start-conditions" && c.want != "budget-file-system" && !f.unmounted {
			t.Errorf("%s: the file system stayed mounted", name)
		}
	}
}

func TestTrialPipePatternWithACleanProbePasses(t *testing.T) {
	f := newFake()
	f.pattern, f.probeClean = "|/bin/true", true
	if rep, out := runFake(t, f); !rep.Pass() {
		t.Fatalf("failed %s\n%s", failed(rep), out)
	}
}

func TestEmptyReportDoesNotPass(t *testing.T) {
	if (&TrialReport{}).Pass() {
		t.Fatal("an empty report passed")
	}
}
