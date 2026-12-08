// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"strings"
	"testing"
	"time"
)

func TestParseRigEnv(t *testing.T) {
	c, err := ParseRigEnv("# comment\nRIG_ID=dev\nRIG_TIER=tier0\nHARNESS_ROOT=/mnt/kb\nRIG_HOSTS=\"a, b\"\n\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != "dev" || c.Tier != Tier0Rig || c.BudgetBytes != BudgetBytes || len(c.Hosts) != 2 {
		t.Errorf("%+v", c)
	}
	bad := map[string]string{
		"no id":            "RIG_TIER=tier0\nHARNESS_ROOT=/mnt/kb",
		"bad tier":         "RIG_ID=x\nRIG_TIER=tier9",
		"no equals":        "RIG_ID=x\nRIG_TIER=tier0\nHARNESS_ROOT=/mnt/kb\nTYPO",
		"budget over 4GiB": "RIG_ID=x\nRIG_TIER=tier0\nHARNESS_ROOT=/mnt/kb\nBUDGET_BYTES=8589934592",
		"budget garbage":   "RIG_ID=x\nRIG_TIER=tier0\nHARNESS_ROOT=/mnt/kb\nBUDGET_BYTES=lots",
		"no root":          "RIG_ID=x\nRIG_TIER=tier0",
	}
	for n, text := range bad {
		if _, err := ParseRigEnv(text); err == nil {
			t.Errorf("%s: accepted", n)
		}
	}
	if _, err := ParseRigEnv("RIG_ID=r1\nRIG_TIER=tier1\nRIG_HOSTS=h1 h2 h3 h4"); err != nil {
		t.Errorf("tier1: %v", err)
	}
}

func campaign() *Campaign {
	return &Campaign{ID: "c1", Rig: "R1", Tier: Tier1Rig, Commit: "abc",
		Systems:     []SystemID{S1, S3, S4},
		Cells:       []Cell{{"W1", Fits, "90/10"}, {"W4", Fits, ""}},
		Repetitions: 3, SeedBase: 42, Limits: "one rig", FirstCampaign: true}
}

func TestCampaignValidate(t *testing.T) {
	if err := campaign().Validate(); err != nil {
		t.Fatal(err)
	}
	mut := map[string]func(*Campaign){
		"limits":         func(c *Campaign) { c.Limits = "" },
		"commit":         func(c *Campaign) { c.Commit = "" },
		"reps":           func(c *Campaign) { c.Repetitions = 0 },
		"S5":             func(c *Campaign) { c.Systems = append(c.Systems, S5) },
		"unknown":        func(c *Campaign) { c.Cells = []Cell{{"W99", Fits, ""}} },
		"size":           func(c *Campaign) { c.Cells = []Cell{{"W4", Spills, ""}} },
		"tier0 on tier1": func(c *Campaign) { c.Cells = []Cell{{"W1", Tier0, ""}} },
		"no system":      func(c *Campaign) { c.Systems = []SystemID{S1, S3}; c.Cells = []Cell{{"W8", Fits, ""}} },
	}
	for n, m := range mut {
		c := campaign()
		m(c)
		if c.Validate() == nil {
			t.Errorf("%s: accepted", n)
		}
	}
	c := campaign()
	c.Tier = Tier0Rig
	if c.Validate() == nil {
		t.Errorf("a tier0 rig must run only the tier0 size")
	}
	c = campaign()
	c.FirstCampaign = false
	c.Systems = append(c.Systems, S5)
	if err := c.Validate(); err != nil {
		t.Errorf("S5 after the first campaign: %v", err)
	}
}

func TestPlanInterleavesAndSeeds(t *testing.T) {
	p, err := Plan(campaign())
	if err != nil {
		t.Fatal(err)
	}
	// W1 runs on S1, S3, S4 (3 systems); W4 on S1, S3, S4 (3). 3 reps each.
	if len(p) != 2*3*3 {
		t.Fatalf("%d runs", len(p))
	}
	// The first system of the three repetitions of the first cell rotates.
	first := map[SystemID]bool{}
	for _, r := range p[:9] {
		if r.Repetition > 0 && (len(first) < 3) {
			// Collect the first system of each repetition.
		}
	}
	firsts := []SystemID{p[0].System, p[3].System, p[6].System}
	for _, s := range firsts {
		first[s] = true
	}
	if len(first) != 3 {
		t.Errorf("the first system of a repetition must rotate: %v", firsts)
	}
	seeds := map[int64]bool{}
	ids := map[string]bool{}
	for _, r := range p {
		if r.Seed < 0 {
			t.Errorf("negative seed")
		}
		seeds[r.Seed] = true
		ids[r.RunID("c1")] = true
	}
	if len(seeds) != len(p) || len(ids) != len(p) {
		t.Errorf("seeds %d, ids %d, runs %d: must all be distinct", len(seeds), len(ids), len(p))
	}
	// Reproducible.
	q, _ := Plan(campaign())
	for i := range p {
		if p[i] != q[i] {
			t.Fatalf("plan is not reproducible at %d", i)
		}
	}
	c := campaign()
	c.SeedBase = 43
	r, _ := Plan(c)
	if r[0].Seed == p[0].Seed {
		t.Errorf("another seed base must change the seeds")
	}
}

func TestPlanSkipsSystemsAWorkloadDoesNotRunOn(t *testing.T) {
	c := campaign()
	c.Systems = []SystemID{S1, S2, S3, S4}
	c.Cells = []Cell{{"W8", Fits, "mech-A"}}
	p, err := Plan(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range p {
		if r.System == S1 || r.System == S3 {
			t.Errorf("W8 planned on %s", r.System)
		}
	}
	if len(p) != 2*3 {
		t.Errorf("%d runs", len(p))
	}
}

func TestCheckSwitches(t *testing.T) {
	d := map[string]string{"backup": "off", "warmup": "off"}
	if err := CheckSwitches(d, map[string]string{"backup": "off", "warmup": "off"}); err != nil {
		t.Error(err)
	}
	if err := CheckSwitches(d, map[string]string{"backup": "on", "warmup": "off"}); err == nil || !strings.Contains(err.Error(), "backup") {
		t.Errorf("%v", err)
	}
	if err := CheckSwitches(d, map[string]string{"backup": "off"}); err == nil {
		t.Errorf("a switch that is not reported")
	}
	if err := CheckSwitches(d, map[string]string{"backup": "off", "warmup": "off", "transfer": "on"}); err == nil {
		t.Errorf("a switch the campaign does not know")
	}
}

func TestCheckCoverage(t *testing.T) {
	p, _ := Plan(campaign())
	listed := map[string]bool{}
	for _, r := range p {
		listed[r.RunID("c1")] = true
	}
	if err := CheckCoverage(p, "c1", listed); err != nil {
		t.Fatal(err)
	}
	delete(listed, p[0].RunID("c1"))
	if err := CheckCoverage(p, "c1", listed); err == nil {
		t.Errorf("a dropped run")
	}
	listed[p[0].RunID("c1")] = true
	listed["c1-w1-fits-x-s1-r9"] = true
	if err := CheckCoverage(p, "c1", listed); err == nil {
		t.Errorf("a run outside the plan")
	}
}

func publishableRun(id string, sys SystemID, tp ...float64) *Descriptor {
	d := goodDescriptor()
	d.RunID = id
	d.System.ID = sys
	d.StartedUTC = time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	d.Repetitions = nil
	for _, v := range tp {
		d.Repetitions = append(d.Repetitions, Repetition{Throughput: v})
	}
	return d
}

func TestFormatFigure(t *testing.T) {
	s, err := FormatFigure(publishableRun("r1", S4, 12100, 12340, 12520))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"12,340 tps (median of 3, range 12,100 to 12,520; S4, 1 servers, rig R1, PostgreSQL 18.7, KingresDB 0.4.0 at abc, 2027-01-02, run r1)"} {
		if s != want {
			t.Errorf("got  %q\nwant %q", s, want)
		}
	}
	d := publishableRun("r1", S4, 1)
	d.Product.Commit = ""
	if _, err := FormatFigure(d); err == nil {
		t.Errorf("a descriptor with a missing field must not format")
	}
}

func TestCommas(t *testing.T) {
	for in, want := range map[float64]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567", -12345: "-12,345", 12339.6: "12,340"} {
		if got := commas(in); got != want {
			t.Errorf("%v: %q, want %q", in, got, want)
		}
	}
}

func TestCheckNoTPCClaim(t *testing.T) {
	if CheckNoTPCClaim("a mix in the shape of TPC-C and one in the shape of TPC-H") != nil {
		t.Errorf("allowed form")
	}
	for _, bad := range []string{"TPC-C result", "we ran TPC-H", "faster on TPC-C"} {
		if CheckNoTPCClaim(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestReportRefusesWhatItMust(t *testing.T) {
	c := campaign()
	runs := []*Descriptor{publishableRun("r1", S1, 100, 101), publishableRun("r2", S4, 90, 91)}
	if _, _, err := Generate(ReportInput{Campaign: c, Runs: runs, Publish: true}); err != nil {
		t.Fatal(err)
	}
	// Missing field.
	bad := publishableRun("r3", S3, 1)
	bad.Product.Commit = ""
	if _, _, err := Generate(ReportInput{Campaign: c, Runs: append(runs, bad), Publish: true}); err == nil {
		t.Errorf("a descriptor with a missing field must stop a publication")
	}
	// Tier 0.
	t0 := publishableRun("r4", S3, 1)
	t0.Rig.Tier = Tier0Rig
	if _, _, err := Generate(ReportInput{Campaign: c, Runs: append(runs, t0), Publish: true}); err == nil {
		t.Errorf("tier 0 figure in a publication")
	}
	// Client bound.
	cb := publishableRun("r5", S3, 1)
	cb.Repetitions[0].ClientBound = true
	if _, _, err := Generate(ReportInput{Campaign: c, Runs: append(runs, cb), Publish: true}); err == nil {
		t.Errorf("client bound figure in a publication")
	}
	// No limits.
	c2 := campaign()
	c2.Limits = ""
	if _, _, err := Generate(ReportInput{Campaign: c2, Runs: runs}); err == nil {
		t.Errorf("no limits paragraph")
	}
}

func TestReportKeepsInvalidRunsAndCounts(t *testing.T) {
	c := campaign()
	c.Publication = "not published, decided 2027-02-01"
	inv := publishableRun("r9", S3, 5)
	inv.Invalid = "client bound"
	runs := []*Descriptor{publishableRun("r1", S1, 100, 101, 102), inv}
	sum, md, err := Generate(ReportInput{Campaign: c, Runs: runs, Publish: true})
	if err != nil {
		t.Fatal(err)
	}
	if sum.ValidRuns != 1 || sum.InvalidRuns != 1 || sum.Invalid["r9"] != "client bound" {
		t.Errorf("%+v", sum)
	}
	for _, want := range []string{"Valid runs: 1", "Invalid runs: 1", "r9: client bound", "Publication: not published, decided 2027-02-01", "Limits: one rig", "setup: S1"} {
		if !strings.Contains(md, want) {
			t.Errorf("%q missing from\n%s", want, md)
		}
	}
	// Not a publication: a descriptor with a missing field is listed as
	// invalid and the report still stands.
	bad := publishableRun("r10", S3, 1)
	bad.Limits = ""
	sum, _, err = Generate(ReportInput{Campaign: c, Runs: append(runs, bad)})
	if err != nil || sum.InvalidRuns != 2 {
		t.Errorf("internal report: %v %+v", err, sum)
	}
	if _, err := sum.JSON(); err != nil {
		t.Error(err)
	}
}

func TestReportSetupLineUnderEveryTable(t *testing.T) {
	c := campaign()
	w2 := publishableRun("r2", S1, 50)
	w2.Workload.ID = "W2a"
	runs := []*Descriptor{publishableRun("r1", S1, 100), w2}
	_, md, err := Generate(ReportInput{Campaign: c, Runs: runs, Publish: true})
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(md, "setup: "); n != 2 {
		t.Errorf("%d setup lines for 2 tables:\n%s", n, md)
	}
}

func TestVerdictTextNeverBareRatio(t *testing.T) {
	a, b := sum(120, 125, 130), sum(100, 105, 110)
	s := VerdictText("S4", a, "S1", b, Compare(a, b, 0.02, true, true))
	for _, want := range []string{"median 125", "range 120 to 130", "median 105", "n=5", "better"} {
		if !strings.Contains(s, want) {
			t.Errorf("%q missing from %q", want, s)
		}
	}
}
