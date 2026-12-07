// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

func do(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var o, e bytes.Buffer
	code := run(args, &o, &e, func(k string) string { return env[k] })
	return code, o.String(), e.String()
}

func TestUsageAndUnknown(t *testing.T) {
	if c, o, _ := do(t, nil); c != exitUsage || !strings.Contains(o, "kingres-bench") {
		t.Errorf("no args: %d", c)
	}
	if c, _, _ := do(t, nil, "help"); c != exitOK {
		t.Errorf("help: %d", c)
	}
	if c, _, e := do(t, nil, "nope"); c != exitUsage || !strings.Contains(e, "unknown command") {
		t.Errorf("unknown: %d %s", c, e)
	}
}

func TestCommandsThatNeedARig(t *testing.T) {
	for _, c := range []string{"describe", "run", "campaign", "aa", "selftest", "clean", "chaos-run", "chaos-replay"} { // selftest and chaos-run need a rig unless -dry-run is given
		if code, _, e := do(t, nil, c); code != exitNeedsRig || !strings.Contains(e, "needs a rig") {
			t.Errorf("%s: %d %s", c, code, e)
		}
	}
}

func TestWorkloadsBudgetCatalogue(t *testing.T) {
	if c, o, _ := do(t, nil, "workloads"); c != 0 || strings.Count(o, "\n") != 14 {
		t.Errorf("workloads: %d\n%s", c, o)
	}
	if c, o, _ := do(t, nil, "budget"); c != 0 || !strings.Contains(o, "2540 MB") {
		t.Errorf("budget: %d\n%s", c, o)
	}
	if c, o, _ := do(t, nil, "catalogue", "-tier", "tier0"); c != 0 || strings.Count(o, "\n") != 6 {
		t.Errorf("catalogue tier0: %d\n%s", c, o)
	}
	if c, _, _ := do(t, nil, "catalogue", "-tier", "x"); c != exitUsage {
		t.Errorf("bad tier")
	}
}

func TestEnvcheck(t *testing.T) {
	good := map[string]string{"HOME": "/mnt/kb/h", "TMPDIR": "/mnt/kb/t", "XDG_CACHE_HOME": "/mnt/kb/c", "GOCACHE": "/mnt/kb/g",
		"GOTMPDIR": "/mnt/kb/gt", "KINGRES_TEST_ROOT": "/mnt/kb/r", "PSQL_HISTORY": "/dev/null"}
	if c, _, _ := do(t, good, "envcheck", "-root", "/mnt/kb"); c != 0 {
		t.Errorf("good: %d", c)
	}
	bad := map[string]string{"HOME": "/home/x"}
	if c, _, e := do(t, bad, "envcheck", "-root", "/mnt/kb"); c != exitFinding || !strings.Contains(e, "refused") {
		t.Errorf("bad: %d %s", c, e)
	}
	if c, _, _ := do(t, good, "envcheck"); c != exitUsage {
		t.Errorf("no root")
	}
}

func TestScheduleNeedsASeedAndIsReproducible(t *testing.T) {
	if c, _, e := do(t, nil, "schedule"); c != exitUsage || !strings.Contains(e, "-seed is required") {
		t.Errorf("no seed: %d %s", c, e)
	}
	_, a, _ := do(t, nil, "schedule", "-seed", "7", "-hours", "1")
	_, b, _ := do(t, nil, "schedule", "-seed", "7", "-hours", "1")
	if a != b || !strings.Contains(a, `"seed": 7`) {
		t.Errorf("schedule is not reproducible")
	}
	if _, err := chaos.ParseSchedule([]byte(a)); err != nil {
		t.Errorf("the printed schedule must parse: %v", err)
	}
	if c, _, _ := do(t, nil, "schedule", "-seed", "1", "-tier", "tier0", "-nemeses", "N3"); c != exitFinding {
		t.Errorf("power off on tier0 must be refused")
	}
}

func TestCheckCommand(t *testing.T) {
	dir := t.TempDir()
	h := &chaos.History{Ops: []chaos.Record{
		{ID: 1, Workload: chaos.WAppend, Op: "insert", Value: 1, InvokeNs: 1, CompleteNs: 2, Type: chaos.OK},
	}, Obs: []chaos.Record{chaos.MakeObs(chaos.ObsAppendFinal, 10, chaos.AppendFinalObs{Values: []int64{1}}),
		chaos.MakeObs(chaos.ObsQuiescence, 11, chaos.QuiescenceObs{Reached: true})}}
	p := filepath.Join(dir, "h.jsonl")
	var buf bytes.Buffer
	chaos.WriteHistory(&buf, h)
	os.WriteFile(p, buf.Bytes(), 0o644)
	if c, o, _ := do(t, nil, "check", "-history", p); c != 0 || !strings.Contains(o, `"violations": null`) && !strings.Contains(o, `"violations": []`) {
		t.Errorf("clean: %d %s", c, o)
	}
	h.Obs[0] = chaos.MakeObs(chaos.ObsAppendFinal, 10, chaos.AppendFinalObs{})
	buf.Reset()
	chaos.WriteHistory(&buf, h)
	os.WriteFile(p, buf.Bytes(), 0o644)
	if c, o, _ := do(t, nil, "check", "-history", p); c != exitFinding || !strings.Contains(o, "lost_write") {
		t.Errorf("lost write: %d %s", c, o)
	}
	if _, o, _ := do(t, nil, "check", "-history", p); !strings.Contains(o, "checks_not_run") || !strings.Contains(o, "linearizab") {
		t.Errorf("the verdict does not say that linearizability did not run: %s", o)
	}
	empty := filepath.Join(dir, "empty.jsonl")
	os.WriteFile(empty, nil, 0o644)
	if c, o, _ := do(t, nil, "check", "-history", empty); c != exitFinding || !strings.Contains(o, "empty_history") {
		t.Errorf("empty history: %d %s", c, o)
	}
	if c, _, _ := do(t, nil, "check", "-history", filepath.Join(dir, "missing")); c != exitUsage {
		t.Errorf("missing file")
	}
}

func descriptor(id string, tp ...float64) *bench.Descriptor {
	d := &bench.Descriptor{SchemaVersion: 1, RunID: id, Kind: bench.KindPerformance, CampaignID: "c1",
		StartedUTC: time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC),
		Product:    bench.Product{Version: "0.4.0", Commit: "abc", PGMajor: 18, PGMinor: 7},
		System:     bench.System{ID: bench.S4, Topology: map[string]string{"h": "server"}},
		Rig:        bench.Rig{ID: "R1", Tier: bench.Tier1Rig, DescribeHash: "d"},
		Settings:   bench.Settings{CommonFileHash: "s"},
		Workload:   bench.WorkloadRun{ID: "W1", ScriptsHash: "h", Commands: []string{"x"}, Size: bench.Fits, MeasureSec: 720, Mode: "prepared"},
		Limits:     "one rig"}
	for _, v := range tp {
		d.Repetitions = append(d.Repetitions, bench.Repetition{Throughput: v})
	}
	return d
}

func writeDesc(t *testing.T, dir string, d *bench.Descriptor) string {
	b, _ := d.Marshal()
	p := filepath.Join(dir, d.RunID, "run.json")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, b, 0o644)
	return p
}

func TestCompareCommand(t *testing.T) {
	dir := t.TempDir()
	a := writeDesc(t, dir, descriptor("a", 120, 125, 130))
	b := writeDesc(t, dir, descriptor("b", 100, 105, 110))
	c, o, _ := do(t, nil, "compare", a, b, "-noise", "0.02")
	if c != 0 || !strings.Contains(o, "better") || !strings.Contains(o, "range 120 to 130") {
		t.Errorf("%d %s", c, o)
	}
	if c, o, _ := do(t, nil, "compare", a, b); c != 0 || !strings.Contains(o, "not qualified") {
		t.Errorf("no noise bound: %d %s", c, o)
	}
	other := descriptor("c", 1)
	other.Rig.ID = "R2"
	cp := writeDesc(t, dir, other)
	if c, o, e := do(t, nil, "compare", a, cp, "-noise", "0.02"); c != exitFinding || o != "" || !strings.Contains(e, "not comparable: rig.id") {
		t.Errorf("not comparable must print no figure: %d %q %q", c, o, e)
	}
	if c, _, _ := do(t, nil, "compare", a); c != exitUsage {
		t.Errorf("one file")
	}
}

func campaignFile(t *testing.T, dir string, limits string) string {
	c := bench.Campaign{ID: "c1", Rig: "R1", Tier: bench.Tier1Rig, Commit: "abc", Systems: []bench.SystemID{bench.S4},
		Cells: []bench.Cell{{Workload: "W1", Size: bench.Fits}}, Repetitions: 2, SeedBase: 1, Limits: limits, FirstCampaign: true}
	b, _ := json.Marshal(c)
	p := filepath.Join(dir, "campaign.json")
	os.WriteFile(p, b, 0o644)
	return p
}

func TestPlanAndReportCommands(t *testing.T) {
	dir := t.TempDir()
	cf := campaignFile(t, dir, "one rig")
	if c, o, _ := do(t, nil, "plan", "-campaign", cf); c != 0 || !strings.Contains(o, "2 runs") {
		t.Errorf("plan: %d %s", c, o)
	}
	runs := filepath.Join(dir, "runs")
	writeDesc(t, runs, descriptor("r1", 100, 101))
	if c, o, _ := do(t, nil, "report", "-campaign", cf, "-runs", runs, "-publish"); c != 0 || !strings.Contains(o, "setup: S4") {
		t.Errorf("report: %d %s", c, o)
	}
	out := filepath.Join(dir, "out")
	if c, _, _ := do(t, nil, "report", "-campaign", cf, "-runs", runs, "-out", out); c != 0 {
		t.Errorf("report -out")
	}
	for _, f := range []string{"summary.json", "summary.md"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Errorf("%s not written", f)
		}
	}
	// A campaign without limits is refused.
	cf2 := campaignFile(t, dir, "")
	if c, _, e := do(t, nil, "report", "-campaign", cf2, "-runs", runs); c != exitFinding || !strings.Contains(e, "limits") {
		t.Errorf("no limits: %d %s", c, e)
	}
	// A tier 0 run in a publication is refused.
	t0 := descriptor("t0", 5)
	t0.Rig.Tier = bench.Tier0Rig
	writeDesc(t, runs, t0)
	if c, _, _ := do(t, nil, "report", "-campaign", cf, "-runs", runs, "-publish"); c != exitFinding {
		t.Errorf("tier 0 in a publication")
	}
}

func TestGateCommand(t *testing.T) {
	dir := t.TempDir()
	w := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	common := w("common.conf", "# common\nwork_mem = '64MB'\nfsync = on\n")
	good := w("good.json", `[{"system":"S1","instance":"a","settings":{"work_mem":"64MB","fsync":"on"},"bench_database":"d","bench_role":"r","preload":["kingres"],"compute_query_id":"on","tls_replication":true,"max_connections":500}]`)
	bad := w("bad.json", `[{"system":"S1","instance":"a","settings":{"work_mem":"4MB","fsync":"on"},"bench_database":"d","bench_role":"r","preload":["kingres"],"compute_query_id":"on","tls_replication":true,"max_connections":500}]`)
	allow := w("allow.json", `[{"setting":"work_mem","reason":"managed by kingresd"}]`)
	if c, _, e := do(t, nil, "gate", "-common", common, "-instances", good, "-clients", "64"); c != exitOK {
		t.Errorf("good: %d %s", c, e)
	}
	if c, o, _ := do(t, nil, "gate", "-common", common, "-instances", bad); c != exitFinding || !strings.Contains(o, "work_mem") {
		t.Errorf("bad: %d %s", c, o)
	}
	if c, _, e := do(t, nil, "gate", "-common", common, "-instances", bad, "-allow", allow); c != exitOK {
		t.Errorf("allowed: %d %s", c, e)
	}
	if c, _, _ := do(t, nil, "gate", "-common", common); c != exitUsage {
		t.Errorf("missing -instances: %d", c)
	}
}

func TestChaosRunDryRunChecksAndWritesFiles(t *testing.T) {
	dir := t.TempDir()
	hist, sched := filepath.Join(dir, "h.jsonl"), filepath.Join(dir, "s.json")
	code, o, e := do(t, nil, "chaos-run", "-dry-run", "-seed", "7", "-minutes", "3", "-history", hist, "-schedule", sched)
	if code != exitOK {
		t.Fatalf("exit %d\n%s\n%s", code, o, e)
	}
	var s dryRunSummary
	if err := json.Unmarshal([]byte(strings.TrimSpace(o)), &s); err != nil || s.Seed != 7 || s.Violations != 0 || s.OK == 0 || s.Applied != s.Healed {
		t.Fatalf("%v %+v", err, s)
	}
	// The history that the run wrote is what `check` reads: the two commands agree.
	if c, _, e := do(t, nil, "check", "-history", hist, "-linearizable"); c != exitOK {
		t.Fatalf("check of the dry run's history: %d %s", c, e)
	}
	if _, err := os.Stat(sched); err != nil {
		t.Fatal(err)
	}
}

func TestChaosRunDryRunMutantIsAFindingAndSeedIsRequired(t *testing.T) {
	if c, _, _ := do(t, nil, "chaos-run", "-dry-run", "-seed", "7", "-minutes", "3", "-mutant"); c != exitFinding {
		t.Errorf("mutant: exit %d, want a finding", c)
	}
	if c, _, e := do(t, nil, "chaos-run", "-dry-run"); c != exitUsage || !strings.Contains(e, "-seed is required") {
		t.Errorf("no seed: %d %s", c, e)
	}
}

func TestSelftestDryRun(t *testing.T) {
	c, o, e := do(t, nil, "selftest", "-dry-run", "-minutes", "3")
	if c != exitOK || !strings.Contains(o, "selftest (dry run): ok") {
		t.Fatalf("%d\n%s\n%s", c, o, e)
	}
}

func TestRigFormsOfChaosRunAndSelftestStillNeedARig(t *testing.T) {
	for _, args := range [][]string{
		{"chaos-run", "-major", "18", "-root", "/x", "-seed", "1"},
		{"selftest", "-major", "19", "-root", "/x"},
		{"selftest", "-trial", "-root", "/x"},
	} {
		if c, _, e := do(t, nil, args...); c != exitNeedsRig || !strings.Contains(e, "needs a rig") {
			t.Errorf("%v: %d %s", args, c, e)
		}
	}
}
