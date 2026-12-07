// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// All figures below are synthetic inputs of the tests, not measurements.

func TestWorkloadRegistry(t *testing.T) {
	want := []string{"W1", "W2a", "W2b", "W3", "W4", "W5", "W6", "W7", "W8", "W9", "W10", "W11", "W12", "W13"}
	if len(Workloads) != len(want) {
		t.Fatalf("got %d workloads, want %d", len(Workloads), len(want))
	}
	seenDir := map[string]bool{}
	for i, w := range Workloads {
		if w.ID != want[i] {
			t.Errorf("position %d: id %s, want %s", i, w.ID, want[i])
		}
		if seenDir[w.Dir] {
			t.Errorf("duplicate directory %s", w.Dir)
		}
		seenDir[w.Dir] = true
		if w.Priority != 1 && w.Priority != 2 {
			t.Errorf("%s: priority %d", w.ID, w.Priority)
		}
		if len(w.Systems) == 0 || len(w.Sizes) == 0 || len(w.Measured) == 0 {
			t.Errorf("%s: systems, sizes or measured empty", w.ID)
		}
		if w.Runner == "" {
			t.Errorf("%s: no runner", w.ID)
		}
	}
}

func TestDecisionB4TwoSizes(t *testing.T) {
	two := map[string]bool{"W1": true, "W2a": true, "W2b": true, "W5": true, "W6": true}
	for _, w := range Workloads {
		if two[w.ID] != w.HasSize(Spills) {
			t.Errorf("%s: spills size is %v, decision P17-B4 says %v", w.ID, w.HasSize(Spills), two[w.ID])
		}
		if !w.HasSize(Fits) {
			t.Errorf("%s: no fits size", w.ID)
		}
	}
}

func TestFailoverWorkloadUsesDriverAndNoPgbench(t *testing.T) {
	w, _ := Lookup("W8")
	if w.Runner != RunnerDriver {
		t.Fatalf("W8 must run by the Go driver, pgbench cannot run a failover test")
	}
	if !w.RunsOn(S2) || !w.RunsOn(S4) || w.RunsOn(S1) {
		t.Fatalf("W8 systems wrong: %v", w.Systems)
	}
}

func TestCitusOnlyAfterFirstCampaign(t *testing.T) {
	for _, w := range Workloads {
		if w.RunsOn(S5) {
			t.Errorf("%s lists S5; S5 joins after the first campaign (P17-B3)", w.ID)
		}
	}
}

func TestWindows(t *testing.T) {
	w1, _ := Lookup("W1")
	if g := WindowFor(w1, Fits); g.WarmupSec != 600 || g.MeasureSec < 720 {
		t.Errorf("write fits window %+v", g)
	}
	if g := WindowFor(w1, Spills); g.MeasureSec != 900 {
		t.Errorf("write spills window %+v", g)
	}
	w4, _ := Lookup("W4")
	if g := WindowFor(w4, Fits); g.WarmupSec != 120 || g.MeasureSec != 300 {
		t.Errorf("read fits window %+v", g)
	}
	if g := WindowFor(w1, Tier0); g.MeasureSec != 30 {
		t.Errorf("tier0 window %+v", g)
	}
	// A 12 minute window holds at least two timed checkpoints of a
	// 5 minute checkpoint_timeout after the first.
	if WindowFor(w1, Fits).MeasureSec < 2*5*60+60 {
		t.Errorf("write window too short for two checkpoint cycles")
	}
}

func TestCheckWriteWindow(t *testing.T) {
	if err := CheckWriteWindow(map[string]int{"a": 2, "b": 3}); err != nil {
		t.Errorf("unexpected: %v", err)
	}
	if err := CheckWriteWindow(map[string]int{"a": 2, "b": 1}); err == nil || !strings.Contains(err.Error(), "instance b") {
		t.Errorf("one instance with one checkpoint must reject: %v", err)
	}
	if err := CheckWriteWindow(nil); err == nil {
		t.Errorf("no counts must reject")
	}
}

func TestOpenLoopRatesUseTheLowestMaximum(t *testing.T) {
	r, err := OpenLoopRates(map[SystemID]float64{S1: 1000, S2: 400, S4: 700})
	if err != nil {
		t.Fatal(err)
	}
	if r[0] != 200 || r[1] != 320 {
		t.Errorf("rates %v, want [200 320]", r)
	}
	if _, err := OpenLoopRates(nil); err == nil {
		t.Errorf("empty set must fail")
	}
	if _, err := OpenLoopRates(map[SystemID]float64{S1: 0}); err == nil {
		t.Errorf("zero maximum must fail")
	}
}

func TestSummarize(t *testing.T) {
	s, err := Summarize([]float64{10, 12, 11, 20, 9})
	if err != nil {
		t.Fatal(err)
	}
	if s.N != 5 || s.Median != 11 || s.Min != 9 || s.Max != 20 {
		t.Errorf("%+v", s)
	}
	if got := s.Spread; got < 11.0/11-0.001 || got > 11.0/11+0.001 {
		t.Errorf("spread %v", got)
	}
	e, _ := Summarize([]float64{1, 3})
	if e.Median != 2 {
		t.Errorf("even median %v", e.Median)
	}
	if _, err := Summarize(nil); !errors.Is(err, ErrNoData) {
		t.Errorf("empty: %v", err)
	}
}

func TestPercentileNearestRank(t *testing.T) {
	v := []float64{5, 1, 4, 2, 3, 9, 8, 7, 6, 10}
	for _, c := range []struct{ p, want float64 }{{50, 5}, {90, 9}, {99, 10}, {100, 10}, {10, 1}} {
		got, err := Percentile(v, c.p)
		if err != nil || got != c.want {
			t.Errorf("p%v = %v, %v; want %v", c.p, got, err, c.want)
		}
	}
	if _, err := Percentile(v, 0); err == nil {
		t.Errorf("p0 must fail")
	}
	// The input is not reordered.
	if v[0] != 5 {
		t.Errorf("input modified")
	}
}

func TestPercentileIsPerRepetitionNotPooled(t *testing.T) {
	// One repetition has a slow tail; pooled p50 would hide it, per
	// repetition p100 shows the spread across repetitions.
	reps := [][]float64{{1, 1, 1, 1}, {1, 1, 1, 100}, {1, 1, 1, 1}}
	s, err := PercentileAcrossRepetitions(reps, 100)
	if err != nil {
		t.Fatal(err)
	}
	if s.Median != 1 || s.Max != 100 || s.N != 3 {
		t.Errorf("%+v", s)
	}
}

func sum(min, med, max float64) Summary {
	return Summary{N: 5, Min: min, Median: med, Max: max}
}

func TestCompareVerdicts(t *testing.T) {
	noise := 0.02
	cases := []struct {
		name string
		a, b Summary
		hib  bool
		want Verdict
	}{
		{"separate and large, higher is better", sum(120, 125, 130), sum(100, 105, 110), true, Better},
		{"separate and large, lower is better", sum(120, 125, 130), sum(100, 105, 110), false, Worse},
		{"overlapping", sum(100, 110, 120), sum(115, 118, 125), true, NoDifference},
		{"touching", sum(100, 105, 110), sum(110, 115, 120), true, NoDifference},
		{"separate but within three noise bounds", sum(103, 104, 105), sum(100, 101, 102), true, NoDifference},
		{"separate, a lower", sum(80, 85, 90), sum(100, 105, 110), true, Worse},
	}
	for _, c := range cases {
		if got := Compare(c.a, c.b, noise, true, c.hib); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if got := Compare(sum(120, 125, 130), sum(100, 105, 110), noise, false, true); got != NotQualified {
		t.Errorf("unqualified: %q", got)
	}
}

func goodDescriptor() *Descriptor {
	return &Descriptor{
		SchemaVersion: SchemaVersion,
		RunID:         "r1", Kind: KindPerformance, CampaignID: "c1",
		StartedUTC: time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC),
		Operator:   "tester",
		Product:    Product{Version: "0.4.0", Commit: "abc", PGMajor: 18, PGMinor: 7},
		System:     System{ID: S4, Topology: map[string]string{"h1": "server"}},
		Rig:        Rig{ID: "R1", Tier: Tier1Rig, DescribeHash: "d1"},
		Settings:   Settings{CommonFileHash: "s1", CommonFile: "x"},
		Workload: WorkloadRun{ID: "W1", ScriptsHash: "h", Commands: []string{"pgbench"}, Size: Fits,
			MeasureSec: 720, Mode: "prepared"},
		Repetitions: []Repetition{{Throughput: 100}, {Throughput: 102}, {Throughput: 101}},
		Limits:      "one rig, one client",
	}
}

func TestMissingFieldsRefuse(t *testing.T) {
	if err := goodDescriptor().Valid(); err != nil {
		t.Fatalf("good descriptor: %v", err)
	}
	mutations := map[string]func(*Descriptor){
		"product.commit":        func(d *Descriptor) { d.Product.Commit = "" },
		"rig.describe_hash":     func(d *Descriptor) { d.Rig.DescribeHash = "" },
		"workload.scripts_hash": func(d *Descriptor) { d.Workload.ScriptsHash = "" },
		"started_utc":           func(d *Descriptor) { d.StartedUTC = time.Time{} },
		"limits":                func(d *Descriptor) { d.Limits = "  " },
		"repetitions":           func(d *Descriptor) { d.Repetitions = nil },
	}
	for name, mut := range mutations {
		d := goodDescriptor()
		mut(d)
		err := d.Valid()
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestPublishable(t *testing.T) {
	d := goodDescriptor()
	if err := d.Publishable(); err != nil {
		t.Fatal(err)
	}
	d.Rig.Tier = Tier0Rig
	if err := d.Publishable(); err == nil {
		t.Errorf("tier 0 must never be publishable")
	}
	d = goodDescriptor()
	d.Repetitions[1].ClientBound = true
	if err := d.Publishable(); err == nil || !strings.Contains(err.Error(), "client bound") {
		t.Errorf("client bound: %v", err)
	}
}

func TestDescriptorRoundTrip(t *testing.T) {
	b, err := goodDescriptor().Marshal()
	if err != nil {
		t.Fatal(err)
	}
	d, err := ParseDescriptor(b)
	if err != nil {
		t.Fatal(err)
	}
	if d.Valid() != nil || d.Workload.ID != "W1" {
		t.Errorf("round trip lost data")
	}
	if _, err := ParseDescriptor([]byte(`{"unknown_field":1}`)); err == nil {
		t.Errorf("unknown field must be refused")
	}
}

func TestComparabilityKeyEachComponent(t *testing.T) {
	b := goodDescriptor()
	b.RunID = "r2"
	if v, err := CompareRuns(goodDescriptor(), b, VaryNothing, 0.02, true); err != nil || v != NoDifference {
		t.Fatalf("identical setups: %v %v", v, err)
	}
	mutations := map[string]func(*Descriptor){
		"rig.id":               func(d *Descriptor) { d.Rig.ID = "R2" },
		"rig.describe_hash":    func(d *Descriptor) { d.Rig.DescribeHash = "d2" },
		"rig.tier":             func(d *Descriptor) { d.Rig.Tier = Tier0Rig },
		"workload.scripts":     func(d *Descriptor) { d.Workload.ScriptsHash = "other" },
		"workload.commands":    func(d *Descriptor) { d.Workload.Commands = []string{"pgbench", "-x"} },
		"workload.size":        func(d *Descriptor) { d.Workload.Size = Spills },
		"workload.measure_sec": func(d *Descriptor) { d.Workload.MeasureSec = 900 },
		"settings.common":      func(d *Descriptor) { d.Settings.CommonFileHash = "s2" },
		"settings.diff":        func(d *Descriptor) { d.Settings.Diff = []SettingDiff{{Setting: "work_mem", Value: "1GB", Reason: "x"}} },
		"product.version":      func(d *Descriptor) { d.Product.Version = "0.4.1" },
		"product.pg_major":     func(d *Descriptor) { d.Product.PGMajor = 19 },
		"system.id":            func(d *Descriptor) { d.System.ID = S2 },
	}
	for comp, mut := range mutations {
		b := goodDescriptor()
		b.RunID = "r2"
		mut(b)
		_, err := CompareRuns(goodDescriptor(), b, VaryNothing, 0.02, true)
		var nc *NotComparable
		if !errors.As(err, &nc) || nc.Component != comp {
			t.Errorf("%s: err = %v", comp, err)
		}
	}
}

func TestDeclaredVariableIsAllowedToDiffer(t *testing.T) {
	b := goodDescriptor()
	b.RunID = "r2"
	b.Product.Version = "0.4.1"
	b.Product.Commit = "def"
	if _, err := CompareRuns(goodDescriptor(), b, VaryBuild, 0.02, true); err != nil {
		t.Errorf("build declared: %v", err)
	}
	if _, err := CompareRuns(goodDescriptor(), b, VaryMajor, 0.02, true); err == nil {
		t.Errorf("a different build with only the major declared must not compare")
	}
}

func TestDifferentDigestsAreNotAPair(t *testing.T) {
	a, b := goodDescriptor(), goodDescriptor()
	b.RunID = "r2"
	a.Repetitions[0].Digests = map[string]string{"q1": "aa"}
	b.Repetitions[0].Digests = map[string]string{"q1": "bb"}
	if _, err := CompareRuns(a, b, VaryNothing, 0.02, true); err == nil || !strings.Contains(err.Error(), "digests differ") {
		t.Errorf("err = %v", err)
	}
}

func TestHashSeparatesParts(t *testing.T) {
	if Hash("ab", "c") == Hash("a", "bc") {
		t.Errorf("hash of parts is ambiguous")
	}
}
