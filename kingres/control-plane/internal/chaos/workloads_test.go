// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"strings"
	"testing"
	"time"
)

func suiteCfg() SuiteConfig {
	return SuiteConfig{Clients: 3, Rate: 60, ProbeRate: 10, Duration: 600 * time.Millisecond, OpTimeout: time.Second, Seed: 9, Groups: 3,
		Accounts: 9, LedgerGroup: 1, Probes: []ProbeTarget{{"i0", 0}, {"i1", 0}, {"i2", 1}}, Host: "sim"}
}

// runSuite runs the suite against a store and returns the checked history.
func runSuite(t *testing.T, cfg SuiteConfig, st Store, outage func()) (*History, *Result) {
	t.Helper()
	rec := NewRecorder()
	s, err := NewSuite(cfg, st, rec)
	if err != nil {
		t.Fatal(err)
	}
	if outage != nil {
		go outage()
	}
	if err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	obs, err := s.Finals(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	obs = append(obs, MakeObs(ObsQuiescence, 1000, QuiescenceObs{Reached: true}))
	h := rec.History(obs)
	res, err := Check(h, Config{})
	if err != nil {
		t.Fatal(err)
	}
	return h, res
}

func TestSuiteCorrectStorePasses(t *testing.T) {
	cfg := suiteCfg()
	store := NewSimStore(cfg.Accounts, MutNone)
	h, res := runSuite(t, cfg, store, func() {
		// an outage in the middle of the run: operations fail or are unknown, nothing is lost
		time.Sleep(200 * time.Millisecond)
		store.Outage(1)
		time.Sleep(150 * time.Millisecond)
		store.Outage(-1)
	})
	if len(res.Violations) != 0 {
		t.Fatalf("a correct store was reported: %+v", res.Violations)
	}
	for _, w := range AllChaosWorkloads {
		if res.Coverage.OpsByWorkload[w] == 0 {
			t.Errorf("workload %s recorded no operation", w)
		}
	}
	types := map[OpType]int{}
	for _, o := range h.Ops {
		types[o.Type]++
	}
	if types[OK] == 0 || types[Info] == 0 || types[Fail] == 0 {
		t.Errorf("a run with an outage should show ok, fail and info operations: %v", types)
	}
	if len(h.Obs) != 6 { // append, twin, bank, probe, ledger, quiescence
		t.Errorf("%d observations", len(h.Obs))
	}
}

func TestSuiteEveryMutantIsCaught(t *testing.T) {
	want := map[SimMutant]string{
		MutAppendLost:    "C3/lost_write",
		MutAppendDup:     "C3/duplicate",
		MutAppendPhantom: "C3/phantom",
		MutTwinHalf:      "C2/half_committed",
		MutBankLeak:      "C2/bank_sum_off",
		MutSeqDup:        "C5/seq_duplicate",
		MutLedgerMissing: "C4/acked_ledger_row_missing",
		MutLedgerBroken:  "C4/chain_does_not_verify",
		MutLedgerShort:   "C4/chain_shorter_without_alert",
		MutProbeLost:     "C1/split_brain",
	}
	if len(want) != len(SimMutants) {
		t.Fatalf("%d expectations for %d mutants", len(want), len(SimMutants))
	}
	for m, kind := range want {
		m, kind := m, kind
		t.Run(string(m), func(t *testing.T) {
			cfg := suiteCfg()
			_, res := runSuite(t, cfg, NewSimStore(cfg.Accounts, m), nil)
			found := false
			for _, k := range res.Kinds() {
				if k == kind {
					found = true
				}
			}
			if !found {
				t.Fatalf("mutant %s: wanted %s, got %v", m, kind, res.Kinds())
			}
		})
	}
}

func TestDropAckedAppendsIsCaughtOnACorrectStore(t *testing.T) {
	cfg := suiteCfg()
	cfg.Workloads = []string{WAppend}
	_, res := runSuite(t, cfg, DropAckedAppends(NewSimStore(cfg.Accounts, MutNone), 5), nil)
	if k := strings.Join(res.Kinds(), ","); k != "C3/lost_write" {
		t.Fatalf("kinds %s", k)
	}
}

func TestSuiteMissingFinalReadDoesNotPass(t *testing.T) {
	cfg := suiteCfg()
	cfg.Workloads = []string{WAppend}
	rec := NewRecorder()
	s, _ := NewSuite(cfg, NewSimStore(0, MutNone), rec)
	if err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := rec.History(nil) // the final read never happened
	res, _ := Check(h, Config{})
	if len(res.Violations) == 0 {
		t.Fatal("a history without the final read passed")
	}
}

func TestSuiteFinalReadErrorIsReported(t *testing.T) {
	cfg := suiteCfg()
	cfg.Workloads = []string{WAppend, WBank}
	st := NewSimStore(cfg.Accounts, MutNone)
	rec := NewRecorder()
	s, _ := NewSuite(cfg, failingFinals{st}, rec)
	obs, err := s.Finals(context.Background(), 5)
	if err == nil || !strings.Contains(err.Error(), "final read of append") {
		t.Fatalf("error %v", err)
	}
	if len(obs) != 1 {
		t.Fatalf("the bank final read should still be returned: %d observations", len(obs))
	}
}

type failingFinals struct{ *SimStore }

func (failingFinals) AppendFinal(context.Context) ([]int64, error) {
	return nil, context.DeadlineExceeded
}

func TestSuiteCapsAndRefusals(t *testing.T) {
	base := suiteCfg()
	for name, mod := range map[string]func(*SuiteConfig){
		"17 clients":      func(c *SuiteConfig) { c.Clients = 17 },
		"201 per second":  func(c *SuiteConfig) { c.Clients = 3; c.Rate = 67 },
		"no duration":     func(c *SuiteConfig) { c.Duration = 0 },
		"unknown":         func(c *SuiteConfig) { c.Workloads = []string{"nope"} },
		"one account":     func(c *SuiteConfig) { c.Accounts = 1 },
		"ledger group":    func(c *SuiteConfig) { c.LedgerGroup = 3 },
		"no probes":       func(c *SuiteConfig) { c.Probes = nil },
		"probe rate zero": func(c *SuiteConfig) { c.ProbeRate = 0 },
	} {
		c := base
		mod(&c)
		if _, err := NewSuite(c, NewSimStore(9, MutNone), NewRecorder()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := NewSuite(base, NewSimStore(9, MutNone), NewRecorder()); err != nil {
		t.Errorf("the base configuration was refused: %v", err)
	}
}

func TestSuiteRunsOnlyOnce(t *testing.T) {
	cfg := suiteCfg()
	cfg.Workloads = []string{WSeq}
	cfg.Duration = 50 * time.Millisecond
	s, _ := NewSuite(cfg, NewSimStore(0, MutNone), NewRecorder())
	if err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Run(context.Background()); err == nil {
		t.Fatal("second run accepted")
	}
}

func TestLaneValuesAreUnique(t *testing.T) {
	seen := map[int64]bool{}
	for l := 0; l < 40; l++ {
		for n := 0; n < 100; n++ {
			v := laneValue(l, n)
			if seen[v] || v == 0 {
				t.Fatalf("value %d repeats or is zero", v)
			}
			seen[v] = true
		}
	}
}
