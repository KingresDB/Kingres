// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
)

func simCfg(seed uint64) RunConfig {
	c := DefaultRunConfig(WorldSpec{Major: 18, Root: "sim", Seed: seed, Groups: 3}, time.Second)
	c.Scale = 300 // five simulated minutes in one real second
	c.WatchEvery = 20 * time.Millisecond
	c.Register = RegisterConfig{Clients: 6, Writers: 2, Keys: 4, Rate: 60, OpTimeout: time.Second}
	c.Suite = SuiteConfig{Clients: 2, Rate: 40, ProbeRate: 10, OpTimeout: time.Second, Accounts: 12}
	return c
}

func hasKind(o *Outcome, kind string) bool {
	for _, k := range o.Check.Kinds() {
		if k == kind {
			return true
		}
	}
	return false
}

func TestExecuteCorrectWorldPasses(t *testing.T) {
	w := &SimWorld{Scale: 300}
	o, err := Execute(context.Background(), w, simCfg(21))
	if err != nil {
		t.Fatal(err)
	}
	if cl, why := o.Class(); cl != "pass" {
		t.Fatalf("class %s: %s (violations %+v)", cl, why, o.Check.Violations)
	}
	if o.Record.Applied == 0 || o.Record.Applied != o.Record.Healed {
		t.Fatalf("applied %d healed %d", o.Record.Applied, o.Record.Healed)
	}
	if w.Outages() == 0 {
		t.Fatal("no fault took the store away: the run proves nothing")
	}
	for _, wl := range append([]string{WMono}, AllChaosWorkloads...) {
		if o.Check.Coverage.OpsByWorkload[wl] == 0 {
			t.Errorf("no operation of %s", wl)
		}
	}
	for _, c := range []string{"C1", "C2", "C3", "HM", "HL", "C4", "C5"} {
		found := false
		for _, r := range o.Check.Coverage.Checks {
			found = found || r == c
		}
		if !found {
			t.Errorf("check %s did not run", c)
		}
	}
	if w.Closed() != 1 {
		t.Errorf("%d clusters closed", w.Closed())
	}
}

func TestExecuteEveryMutantFails(t *testing.T) {
	for _, m := range SimMutants {
		m := m
		t.Run(string(m), func(t *testing.T) {
			t.Parallel()
			o, err := Execute(context.Background(), &SimWorld{Scale: 300, Mutant: m}, simCfg(22))
			if err != nil {
				t.Fatal(err)
			}
			if cl, _ := o.Class(); cl != "fail" {
				t.Fatalf("mutant %s counted as %s", m, cl)
			}
		})
	}
}

func TestExecuteClientMutantsAreCaught(t *testing.T) {
	for mut, kind := range map[string]string{MutantDropAppend: "C3/lost_write", MutantStaleRead: "HM/stale_read"} {
		mut, kind := mut, kind
		t.Run(mut, func(t *testing.T) {
			t.Parallel()
			c := simCfg(23)
			c.Mutant = mut
			o, err := Execute(context.Background(), &SimWorld{Scale: 300}, c)
			if err != nil {
				t.Fatal(err)
			}
			if !hasKind(o, kind) {
				t.Fatalf("mutant %s: wanted %s, got %v", mut, kind, o.Check.Kinds())
			}
			if cl, _ := o.Class(); cl != "fail" {
				t.Fatalf("class %s", cl)
			}
		})
	}
	c := simCfg(23)
	c.Mutant = "nope"
	if _, err := Execute(context.Background(), &SimWorld{Scale: 300}, c); err == nil {
		t.Fatal("an unknown mutant was accepted")
	}
}

func TestExecuteWatcherHardStopHealsAndStops(t *testing.T) {
	w := &SimWorld{Scale: 300, Hook: func(call int, s *bench.Sample) {
		if call >= 15 { // the budget file system passes 75 percent
			s.BudgetUsed = 80 * s.BudgetTotal / 100
		}
	}}
	start := time.Now()
	o, err := Execute(context.Background(), w, simCfg(24))
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 900*time.Millisecond {
		t.Errorf("the run took %s: it was not stopped early", time.Since(start))
	}
	if o.Status != "budget_stop" {
		t.Fatalf("status %q", o.Status)
	}
	if o.Record.Applied != o.Record.Healed {
		t.Fatalf("a fault was left applied: %d applied, %d healed", o.Record.Applied, o.Record.Healed)
	}
	if cl, why := o.Class(); cl != "fail" || !strings.Contains(why, "budget_stop") {
		t.Fatalf("class %s: %s", cl, why)
	}
	if w.Closed() != 1 {
		t.Errorf("the cluster was not closed")
	}
	// no final read after a hard stop: the history says so by missing observations
	if len(o.Check.Violations) == 0 {
		t.Error("a stopped run's history is complete")
	}
}

func TestExecuteWatcherStopsNewWorkAndStillReadsTheEnd(t *testing.T) {
	w := &SimWorld{Scale: 300, Hook: func(call int, s *bench.Sample) {
		if call >= 15 {
			s.MemAvailable = 25 * bench.GiB / 10 // below 3 GiB, above 2
		}
	}}
	o, err := Execute(context.Background(), w, simCfg(25))
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != StatusStoppedEarly {
		t.Fatalf("status %q", o.Status)
	}
	if cl, why := o.Class(); cl != "inconclusive" || !strings.Contains(why, "early") {
		t.Fatalf("class %s: %s (violations %+v)", cl, why, o.Check.Violations)
	}
	if len(o.Decisions) != 1 {
		t.Errorf("a standing decision was recorded %d times", len(o.Decisions))
	}
	if o.Record.Applied != o.Record.Healed {
		t.Errorf("applied %d healed %d", o.Record.Applied, o.Record.Healed)
	}
	if len(o.Check.Violations) != 0 {
		t.Errorf("the final reads should still have run: %+v", o.Check.Violations)
	}
}

func TestExecuteOutsideWriteIsAFailure(t *testing.T) {
	w := &SimWorld{Scale: 300, Hook: func(call int, s *bench.Sample) {
		if call >= 10 {
			s.CFree -= 300 * bench.MiB
			s.OwnWritten = 300 * bench.MiB // the run itself wrote it
		}
	}}
	o, err := Execute(context.Background(), w, simCfg(26))
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != "outside_write" {
		t.Fatalf("status %q", o.Status)
	}
	if cl, _ := o.Class(); cl != "fail" {
		t.Fatalf("class %s", cl)
	}
}

func TestExecuteRefusesToStartOnAFullMachine(t *testing.T) {
	w := &SimWorld{Scale: 300, Hook: func(_ int, s *bench.Sample) { s.CFree = 10 * bench.GiB }}
	_, err := Execute(context.Background(), w, simCfg(27))
	var sr *StartRefused
	if !errors.As(err, &sr) || !strings.Contains(err.Error(), "C:") {
		t.Fatalf("error %v", err)
	}
	if w.Closed() != 1 {
		t.Error("the cluster that was formed was not closed")
	}
}

func TestExecuteStartAndInputErrors(t *testing.T) {
	boom := errors.New("no cluster")
	if _, err := Execute(context.Background(), &SimWorld{StartError: boom}, simCfg(1)); !errors.Is(err, boom) {
		t.Errorf("start error: %v", err)
	}
	c := simCfg(1)
	c.Duration = 0
	if _, err := Execute(context.Background(), &SimWorld{}, c); err == nil {
		t.Error("zero duration")
	}
	c = simCfg(1)
	c.Suite.Clients = 17
	if _, err := Execute(context.Background(), &SimWorld{Scale: 300}, c); err == nil {
		t.Error("17 clients")
	}
}

func TestExecuteInterruptedByTheCaller(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	w := &SimWorld{Scale: 30}
	c := simCfg(28)
	c.Scale = 30
	c.Duration = 5 * time.Second
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	if _, err := Execute(ctx, w, c); err == nil {
		t.Fatal("an interrupted run reported success")
	}
	if w.Closed() != 1 {
		t.Error("the cluster was not closed after the interruption")
	}
}

func TestExecuteSameSeedSameSchedule(t *testing.T) {
	a, err := Execute(context.Background(), &SimWorld{Scale: 300}, simCfg(5))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Execute(context.Background(), &SimWorld{Scale: 300}, simCfg(5))
	if err != nil {
		t.Fatal(err)
	}
	ja, _ := a.Schedule.JSON()
	jb, _ := b.Schedule.JSON()
	if string(ja) != string(jb) {
		t.Fatal("the same seed gave two schedules")
	}
}

func TestClassOfAnOutcome(t *testing.T) {
	ok := func() *Outcome {
		return &Outcome{Record: &RunRecord{Applied: 2, Healed: 2}, Check: &Result{}, Status: StatusComplete}
	}
	if cl, _ := ok().Class(); cl != "pass" {
		t.Error("clean")
	}
	o := ok()
	o.Record.Healed = 1
	if cl, why := o.Class(); cl != "fail" || !strings.Contains(why, "left applied") {
		t.Errorf("%s %s", cl, why)
	}
	o = ok()
	o.Check.Budget.Beyond, o.Check.Budget.Reason = true, "x"
	if cl, _ := o.Class(); cl != "inconclusive" {
		t.Errorf("beyond budget: %s", cl)
	}
	o = ok()
	o.Check.Budget.Beyond = true
	o.Check.Violations = []Violation{{Check: "C3", Kind: "lost_write"}}
	if cl, _ := o.Class(); cl != "fail" {
		t.Errorf("a violation beyond budget is still a violation: %s", cl)
	}
	o = ok()
	o.FinalErr = errors.New("x")
	if cl, _ := o.Class(); cl != "inconclusive" {
		t.Errorf("final error: %s", cl)
	}
	o = ok()
	o.Check.Violations = []Violation{{Check: "INPUT", Kind: "missing_observation"}}
	if cl, _ := o.Class(); cl != "inconclusive" {
		t.Errorf("input only: %s", cl)
	}
}

// a key whose linearizability search ran out of states is no finding: the run is inconclusive, never a pass
func TestClassOfAnUndecidedKey(t *testing.T) {
	o := &Outcome{Status: StatusComplete, Record: &RunRecord{}, Check: &Result{}}
	o.Check.violate("HL", "linearizability_undecided", "the search of key k0 stopped")
	if cl, _ := o.Class(); cl != "inconclusive" {
		t.Fatalf("class %s", cl)
	}
	o.Check.violate("C1", "lost_write", "x")
	if cl, _ := o.Class(); cl != "fail" {
		t.Fatalf("class %s", cl)
	}
}

// A fall of free space that the run's own processes did not write is another
// job's on a shared machine: it does not stop the run (the attribution of
// design 5.3 rule 2); only the much larger global bound does.
func TestExecuteIgnoresAFallOthersCaused(t *testing.T) {
	w := &SimWorld{Scale: 300, Hook: func(call int, s *bench.Sample) {
		if call >= 10 {
			s.CFree -= 300 * bench.MiB // nothing of the run wrote it
		}
	}}
	o, err := Execute(context.Background(), w, simCfg(26))
	if err != nil {
		t.Fatal(err)
	}
	if o.Status == "outside_write" {
		t.Fatalf("a fall that the run did not write stopped it: %+v", o.Decisions)
	}
}

func TestExecuteStopsOnTheGlobalBoundWhoeverWroteIt(t *testing.T) {
	w := &SimWorld{Scale: 300, Hook: func(call int, s *bench.Sample) {
		if call >= 10 {
			s.RootFree -= bench.OutsideWriteGlobalLimit + bench.MiB
		}
	}}
	o, err := Execute(context.Background(), w, simCfg(26))
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != "outside_write" {
		t.Fatalf("status %q", o.Status)
	}
}

func TestExecuteOutsideWriteMutantNeedsAPath(t *testing.T) {
	cfg := simCfg(28)
	cfg.Mutant = MutantOutsideWrite
	if _, err := Execute(context.Background(), &SimWorld{Scale: 300}, cfg); err == nil || !strings.Contains(err.Error(), "OutsidePath") {
		t.Fatalf("error %v", err)
	}
}
