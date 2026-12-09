// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// withWorld installs a simulated world for the duration of a test.
func withWorld(t *testing.T, w *chaos.SimWorld) {
	t.Helper()
	old := worldFor
	worldFor = func(int, string, func(string) string) (chaos.World, error) { return w, nil }
	t.Cleanup(func() { worldFor = old })
}

func launchEnv(root string) map[string]string {
	return map[string]string{"HOME": root + "/home", "TMPDIR": root + "/tmp", "XDG_CACHE_HOME": root + "/cache", "GOCACHE": root + "/gocache",
		"GOTMPDIR": root + "/gotmp", "KINGRES_TEST_ROOT": root + "/test", "PSQL_HISTORY": "/dev/null"}
}

const simRoot = "/campaign"

func TestRealFormsExitThreeWhileNoClusterIsWired(t *testing.T) {
	if worldFor != nil || trialFor != nil {
		t.Fatal("a cluster is wired in a build that has none")
	}
	for _, a := range [][]string{{"chaos-run", "-major", "18", "-root", simRoot, "-seed", "1"}, {"selftest", "-major", "18", "-root", simRoot},
		{"selftest", "-trial", "-root", simRoot}} {
		if c, _, e := do(t, launchEnv(simRoot), a...); c != exitNeedsRig || !strings.Contains(e, "not available in this build") {
			t.Errorf("%v: %d %s", a, c, e)
		}
	}
}

func TestRealChaosRunWritesFilesAndPasses(t *testing.T) {
	withWorld(t, &chaos.SimWorld{Scale: 300})
	dir := t.TempDir()
	hist, sched := filepath.Join(dir, "h.jsonl"), filepath.Join(dir, "s.json")
	c, o, e := do(t, launchEnv(simRoot), "chaos-run", "-major", "18", "-root", simRoot, "-seed", "31", "-minutes", "5", "-scale", "100", "-watch", "20ms", "-history", hist, "-schedule", sched)
	if c != exitOK {
		t.Fatalf("exit %d\n%s\n%s", c, o, e)
	}
	if !strings.Contains(o, `"class":"pass"`) || !strings.Contains(o, `"seed":31`) {
		t.Errorf("summary %s", o)
	}
	// the history it wrote is checkable on its own with the check command
	if c, _, e := do(t, nil, "check", "-history", hist, "-linearizable"); c != exitOK {
		t.Errorf("check of the written history: %d %s", c, e)
	}
	if b, err := os.ReadFile(sched); err != nil || !strings.Contains(string(b), "events") {
		t.Errorf("schedule file: %v %s", err, b)
	}
}

func TestRealChaosRunMutantsAreFindings(t *testing.T) {
	for _, m := range []string{chaos.MutantDropAppend, chaos.MutantStaleRead} {
		withWorld(t, &chaos.SimWorld{Scale: 300})
		c, o, e := do(t, launchEnv(simRoot), "chaos-run", "-major", "19", "-root", simRoot, "-seed", "32", "-minutes", "5", "-scale", "300", "-watch", "20ms", "-mutant", m)
		if c != exitFinding || !strings.Contains(o, `"class":"fail"`) || !strings.Contains(e, "FINDING") {
			t.Errorf("%s: exit %d\n%s\n%s", m, c, o, e)
		}
	}
}

func TestRealChaosRunStoppedEarlyIsInconclusive(t *testing.T) {
	withWorld(t, &chaos.SimWorld{Scale: 300, Hook: func(call int, s *bench.Sample) {
		if call >= 15 {
			s.MemAvailable = 2500 * bench.MiB
		}
	}})
	c, o, e := do(t, launchEnv(simRoot), "chaos-run", "-major", "18", "-root", simRoot, "-seed", "33", "-minutes", "5", "-scale", "300", "-watch", "20ms")
	if c != exitInconclusive || !strings.Contains(o, `"class":"inconclusive"`) || !strings.Contains(e, "inconclusive") {
		t.Errorf("exit %d\n%s\n%s", c, o, e)
	}
}

func TestRealChaosRunBudgetStopIsAFinding(t *testing.T) {
	withWorld(t, &chaos.SimWorld{Scale: 300, Hook: func(call int, s *bench.Sample) {
		if call >= 15 {
			s.BudgetUsed = 80 * s.BudgetTotal / 100
		}
	}})
	c, o, _ := do(t, launchEnv(simRoot), "chaos-run", "-major", "18", "-root", simRoot, "-seed", "34", "-minutes", "5", "-scale", "300", "-watch", "20ms")
	if c != exitFinding || !strings.Contains(o, `"status":"budget_stop"`) {
		t.Errorf("exit %d\n%s", c, o)
	}
}

func TestRealFormsRefuse(t *testing.T) {
	withWorld(t, &chaos.SimWorld{Scale: 300})
	good := launchEnv(simRoot)
	cases := map[string]struct {
		env  map[string]string
		args []string
		want string
	}{
		"no major":       {good, []string{"chaos-run", "-root", simRoot, "-seed", "1"}, "-major is 18 or 19"},
		"major 17":       {good, []string{"chaos-run", "-major", "17", "-root", simRoot, "-seed", "1"}, "-major is 18 or 19"},
		"no seed":        {good, []string{"chaos-run", "-major", "18", "-root", simRoot}, "-seed is required"},
		"relative root":  {good, []string{"chaos-run", "-major", "18", "-root", "x", "-seed", "1"}, "absolute"},
		"too long":       {good, []string{"chaos-run", "-major", "18", "-root", simRoot, "-seed", "1", "-minutes", "500"}, "-minutes"},
		"four groups":    {good, []string{"chaos-run", "-major", "18", "-root", simRoot, "-seed", "1", "-groups", "4"}, "-groups"},
		"slow watcher":   {good, []string{"chaos-run", "-major", "18", "-root", simRoot, "-seed", "1", "-watch", "2s"}, "-watch"},
		"env outside":    {map[string]string{"HOME": "/home/x"}, []string{"selftest", "-major", "18", "-root", simRoot, "-seed", "1"}, "refused"},
		"selftest no id": {good, []string{"selftest", "-root", simRoot}, "-major"},
	}
	for name, c := range cases {
		if code, _, e := do(t, c.env, c.args...); code != exitUsage || !strings.Contains(e, c.want) {
			t.Errorf("%s: exit %d %q", name, code, e)
		}
	}
}

func TestRealFormRefusesAFullMachineAndAFailedStart(t *testing.T) {
	withWorld(t, &chaos.SimWorld{Scale: 300, Hook: func(_ int, s *bench.Sample) { s.CFree = 5 * bench.GiB }})
	if c, _, e := do(t, launchEnv(simRoot), "chaos-run", "-major", "18", "-root", simRoot, "-seed", "1", "-minutes", "1", "-scale", "300"); c != exitUsage || !strings.Contains(e, "refused") {
		t.Errorf("full machine: %d %s", c, e)
	}
	withWorld(t, &chaos.SimWorld{StartError: errors.New("no cluster")})
	if c, _, e := do(t, launchEnv(simRoot), "chaos-run", "-major", "18", "-root", simRoot, "-seed", "1", "-minutes", "1"); c != exitUsage || !strings.Contains(e, "no cluster") {
		t.Errorf("failed start: %d %s", c, e)
	}
	old := worldFor
	worldFor = func(int, string, func(string) string) (chaos.World, error) {
		return nil, errors.New("no such major installed")
	}
	defer func() { worldFor = old }()
	if c, _, e := do(t, launchEnv(simRoot), "selftest", "-major", "19", "-root", simRoot, "-seed", "1"); c != exitUsage || !strings.Contains(e, "no such major") {
		t.Errorf("no world: %d %s", c, e)
	}
}

type smokeWorld struct {
	*chaos.SimWorld
	err    error
	called bool
}

func (s *smokeWorld) SmokeSystems(_ context.Context, _ chaos.WorldSpec, _ io.Writer) error {
	s.called = true
	return s.err
}

func TestRealSelftestRunsTheSystemsSmokeFirstAndFailsOnIt(t *testing.T) {
	for _, serr := range []error{nil, errors.New("W2a: rows affected mismatch")} {
		w := &smokeWorld{SimWorld: &chaos.SimWorld{Scale: 300}, err: serr}
		old := worldFor
		worldFor = func(int, string, func(string) string) (chaos.World, error) { return w, nil }
		c, o, e := do(t, launchEnv(simRoot), "selftest", "-major", "18", "-root", simRoot, "-seed", "44", "-minutes", "5", "-mutant-minutes", "2", "-scale", "100", "-watch", "20ms")
		worldFor = old
		if !w.called {
			t.Fatal("the smoke was not run")
		}
		if serr == nil && (c != exitOK || strings.Contains(e, "no workload smoke")) {
			t.Errorf("with a good smoke: %d %s %s", c, o, e)
		}
		if serr != nil && (c != exitFinding || !strings.Contains(e, "workload smoke") || strings.Contains(o, `"class"`)) {
			t.Errorf("with a failed smoke the chaos runs must not start: %d %s %s", c, o, e)
		}
	}
}

func TestRealSelftestPassesAndCatchesBothMutants(t *testing.T) {
	withWorld(t, &chaos.SimWorld{Scale: 300})
	c, o, e := do(t, launchEnv(simRoot), "selftest", "-major", "18", "-root", simRoot, "-seed", "41", "-minutes", "5", "-mutant-minutes", "5", "-scale", "100", "-watch", "20ms")
	if c != exitOK || !strings.Contains(o, "selftest (PostgreSQL 18): ok") {
		t.Fatalf("exit %d\n%s\n%s", c, o, e)
	}
	if strings.Count(o, `"class"`) != 3 || !strings.Contains(o, chaos.MutantDropAppend) || !strings.Contains(o, chaos.MutantStaleRead) {
		t.Errorf("three runs expected\n%s", o)
	}
	if !strings.Contains(e, "no workload smoke") {
		t.Errorf("the missing smoke is not said: %s", e)
	}
}

func TestRealSelftestFailsWhenTheCorrectRunIsNotClean(t *testing.T) {
	withWorld(t, &chaos.SimWorld{Scale: 300, Mutant: chaos.MutBankLeak}) // the world itself is broken
	c, _, e := do(t, launchEnv(simRoot), "selftest", "-major", "18", "-root", simRoot, "-seed", "42", "-minutes", "5", "-mutant-minutes", "5", "-scale", "300", "-watch", "20ms")
	if c != exitFinding || !strings.Contains(e, "the correct run is fail") {
		t.Errorf("exit %d %s", c, e)
	}
}

// A mutant run so short that it recorded nothing proves nothing: the checker reports
// no lost write, and the self-test must say so and fail, not pass.
func TestRealSelftestFailsWhenAMutantIsNotCaught(t *testing.T) {
	withWorld(t, &chaos.SimWorld{Scale: 300})
	// one minute at 300x is 200 ms: the register has not been written four times, so the stale mutant has nothing to serve
	c, _, e := do(t, launchEnv(simRoot), "selftest", "-major", "18", "-root", simRoot, "-seed", "43", "-minutes", "5", "-mutant-minutes", "0.02", "-scale", "300", "-watch", "20ms")
	if c != exitFinding || !strings.Contains(e, "did not report the mutant") {
		t.Errorf("exit %d %s", c, e)
	}
}

type fakeTrial struct{ bench.TrialMachine }

func TestTrialFlagWiring(t *testing.T) {
	old := trialFor
	defer func() { trialFor = old }()
	trialFor = func(root string) (bench.TrialMachine, error) { return nil, errors.New("cannot mount here") }
	if c, _, e := do(t, nil, "selftest", "-trial", "-root", "/camp"); c != exitUsage || !strings.Contains(e, "cannot mount here") {
		t.Errorf("%d %s", c, e)
	}
	for _, r := range []string{"", "rel", "/tmp/x", "/dev/shm/x", "/run/x"} {
		args := []string{"selftest", "-trial"}
		if r != "" {
			args = append(args, "-root", r)
		}
		if c, _, _ := do(t, nil, args...); c != exitUsage {
			t.Errorf("root %q accepted", r)
		}
	}
}

// trialMachine is a machine that meets the contract.
type trialMachine struct{ used int64 }

func (m *trialMachine) Baseline() (bench.Sample, error) {
	return bench.Sample{CFree: 100 * bench.GiB, MemAvailable: 20 * bench.GiB, RootFree: 100 * bench.GiB}, nil
}
func (m *trialMachine) MountBudget(context.Context) (string, bench.Sampler, error) {
	return "/camp/budget", m, nil
}
func (m *trialMachine) CorePattern() (string, error)               { return "/camp/budget/core", nil }
func (m *trialMachine) ProbeCore(context.Context) (bool, error)    { return true, nil }
func (m *trialMachine) Refusals(context.Context) ([]string, error) { return nil, nil }
func (m *trialMachine) Ballast(_ context.Context, p int) (func() error, error) {
	m.used = bench.BudgetBytes * int64(p) / 100
	return func() error { return nil }, nil
}
func (m *trialMachine) StartShortRun(context.Context) (bench.ShortRun, error) { return m, nil }
func (m *trialMachine) Stop(context.Context) error                            { return nil }
func (m *trialMachine) CoreFiles() ([]string, error)                          { return nil, nil }
func (m *trialMachine) Unmount(context.Context) error                         { return nil }
func (m *trialMachine) Sample() (bench.Sample, error) {
	return bench.Sample{BudgetUsed: m.used, BudgetTotal: bench.BudgetBytes, RootFree: 100 * bench.GiB, TmpFree: bench.GiB, CFree: 100 * bench.GiB, MemAvailable: 20 * bench.GiB}, nil
}
func (m *trialMachine) Processes() ([]bench.ProcInfo, error) { return nil, nil }

func TestTrialRunsThroughTheCommand(t *testing.T) {
	old := trialFor
	defer func() { trialFor = old }()
	trialFor = func(string) (bench.TrialMachine, error) { return &trialMachine{}, nil }
	c, o, e := do(t, nil, "selftest", "-trial", "-root", "/camp")
	if c != exitOK || !strings.Contains(o, "selftest -trial: ok") || strings.Count(o, " pass ") < 6 {
		t.Fatalf("exit %d\n%s\n%s", c, o, e)
	}
}
