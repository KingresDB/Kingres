// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestBudgetSumMatchesDesign(t *testing.T) {
	table, total, err := CheckBudget(Tier0Budget(), BudgetBytes)
	if err != nil {
		t.Fatal(err)
	}
	// Design 5.3 rule 3: about 2,540 MB, 59 percent of 4 GiB. Rounding of
	// the overshoot of the WAL differs by a few MB.
	if total < 2500 || total > 2600 {
		t.Errorf("total %d MB, design says about 2540", total)
	}
	if len(table) != 9 {
		t.Errorf("table has %d lines", len(table))
	}
}

func TestBudgetRefusals(t *testing.T) {
	s := Tier0Budget()
	s.TableDataMB = 1000
	if _, _, err := CheckBudget(s, BudgetBytes); err == nil || !strings.Contains(err.Error(), "exceeds 60 percent") {
		t.Errorf("over the working share: %v", err)
	}
	if _, _, err := CheckBudget(Tier0Budget(), 8*GiB); err == nil {
		t.Errorf("a budget above 4 GiB needs a decision of the owner")
	}
	if _, _, err := CheckBudget(Tier0Budget(), 0); err == nil {
		t.Errorf("zero budget")
	}
}

func okRequest() Tier0Request {
	return Tier0Request{PgbenchScale: 5, KVRows: 200000, AnalyticMB: 100, Servers: 3, Instances: 6, SystemsAtOnce: 1,
		Clients: 16, RatePerSec: 200, LoaderMBPerSec: 20, DurationSec: 60, PerTxLog: true, GOMAXPROCS: 2}
}

func TestTier0RequestCaps(t *testing.T) {
	if errs := okRequest().Check(); len(errs) != 0 {
		t.Fatalf("at the caps: %v", errs)
	}
	mut := map[string]func(*Tier0Request){
		"scale":      func(r *Tier0Request) { r.PgbenchScale = 6 },
		"kv":         func(r *Tier0Request) { r.KVRows = 200001 },
		"analytic":   func(r *Tier0Request) { r.AnalyticMB = 101 },
		"servers":    func(r *Tier0Request) { r.Servers = 4 },
		"instances":  func(r *Tier0Request) { r.Instances = 7 },
		"systems":    func(r *Tier0Request) { r.SystemsAtOnce = 2 },
		"clients":    func(r *Tier0Request) { r.Clients = 17 },
		"unlimited":  func(r *Tier0Request) { r.RatePerSec = 0 },
		"rate":       func(r *Tier0Request) { r.RatePerSec = 201 },
		"loader":     func(r *Tier0Request) { r.LoaderMBPerSec = 21 },
		"txlog":      func(r *Tier0Request) { r.DurationSec = 61 },
		"gomaxprocs": func(r *Tier0Request) { r.GOMAXPROCS = 8 },
	}
	for n, m := range mut {
		r := okRequest()
		m(&r)
		if len(r.Check()) != 1 {
			t.Errorf("%s: want exactly one violation, got %v", n, r.Check())
		}
	}
}

func baseSample() Sample {
	return Sample{BudgetUsed: 1 * GiB, BudgetTotal: BudgetBytes, RootFree: 80 * GiB, TmpFree: 80 * GiB, CFree: 100 * GiB, MemAvailable: 12 * GiB}
}

func TestCheckStart(t *testing.T) {
	if err := CheckStart(baseSample()); err != nil {
		t.Fatal(err)
	}
	s := baseSample()
	s.CFree = 39 * GiB
	if CheckStart(s) == nil {
		t.Errorf("C: below 40 GiB")
	}
	s = baseSample()
	s.MemAvailable = 5 * GiB
	if CheckStart(s) == nil {
		t.Errorf("memory below 6 GiB")
	}
	s = baseSample()
	s.BudgetTotal = 8 * GiB
	if CheckStart(s) == nil {
		t.Errorf("budget file system above the hard maximum")
	}
}

func TestJudgeLines(t *testing.T) {
	st := baseSample()
	cases := []struct {
		name   string
		mut    func(*Sample)
		action Action
		status string
	}{
		{"quiet", func(s *Sample) {}, Continue, ""},
		{"64 percent", func(s *Sample) { s.BudgetUsed = pct(0.64) }, Continue, ""},
		{"65 percent", func(s *Sample) { s.BudgetUsed = pct(0.65) }, StopNewWork, ""},
		{"75 percent", func(s *Sample) { s.BudgetUsed = pct(0.75) }, HealAndStop, "budget_stop"},
		{"90 percent (fill on purpose)", func(s *Sample) { s.BudgetUsed = pct(0.90) }, HealAndStop, "budget_stop"},
		{"root fell 201 MB", func(s *Sample) { s.RootFree -= 201 * MiB }, HealAndStop, "outside_write"},
		{"root fell 199 MB", func(s *Sample) { s.RootFree -= 199 * MiB }, Continue, ""},
		{"tmp fell", func(s *Sample) { s.TmpFree -= 300 * MiB }, HealAndStop, "outside_write"},
		{"C: fell", func(s *Sample) { s.CFree -= 250 * MiB }, HealAndStop, "outside_write"},
		{"C: low", func(s *Sample) { s.CFree = 24 * GiB }, HealAndStop, "c_low"},
		{"memory 2.5 GiB", func(s *Sample) { s.MemAvailable = 5 * GiB / 2 }, StopNewWork, ""},
		{"memory 1.9 GiB", func(s *Sample) { s.MemAvailable = 1900 * MiB }, HealAndStop, "memory_stop"},
		{"history cap", func(s *Sample) { s.HistoryBytes = HistoryCap }, HealAndStop, "history_cap"},
		{"collector cap", func(s *Sample) { s.CollectorBytes = CollectorCap }, HealAndStop, "collector_cap"},
	}
	for _, c := range cases {
		cur := st
		c.mut(&cur)
		d := Judge(st, cur)
		if d.Action != c.action || d.Status != c.status {
			t.Errorf("%s: got %v %q (%s), want %v %q", c.name, d.Action, d.Status, d.Reason, c.action, c.status)
		}
	}
}

func TestJudgeMostSevereWins(t *testing.T) {
	st := baseSample()
	cur := st
	cur.BudgetUsed = pct(0.66) // StopNewWork
	cur.MemAvailable = 1 * GiB // HealAndStop
	if d := Judge(st, cur); d.Action != HealAndStop || d.Status != "memory_stop" {
		t.Errorf("got %+v", d)
	}
}

func TestJudgeProcesses(t *testing.T) {
	ok := []ProcInfo{{PID: 1, Name: "postgres", RSSBytes: 300 * MiB, WriteBytes: GiB}}
	if d := JudgeProcesses(ok); d.Action != Continue {
		t.Errorf("%+v", d)
	}
	if d := JudgeProcesses([]ProcInfo{{PID: 2, Name: "postgres", RSSBytes: 2*GiB + 1}}); d.Status != "process_memory" {
		t.Errorf("no process over 2 GiB: %+v", d)
	}
	if d := JudgeProcesses([]ProcInfo{{PID: 2, RSSBytes: 2 * GiB}}); d.Action != Continue {
		t.Errorf("exactly 2 GiB is the limit, not over it: %+v", d)
	}
	many := make([]ProcInfo, MaxProcesses+1)
	if d := JudgeProcesses(many); d.Status != "process_cap" {
		t.Errorf("%+v", d)
	}
	w := []ProcInfo{{WriteBytes: 20 * GiB}, {WriteBytes: 5 * GiB}}
	if d := JudgeProcesses(w); d.Status != "write_cap" {
		t.Errorf("write-volume cap: %+v", d)
	}
}

// fakeSampler is the fill-on-purpose fake: every reading fills the budget
// file system by a step.
type fakeSampler struct {
	cur   Sample
	step  int64
	procs []ProcInfo
	err   error
	calls int
}

func (f *fakeSampler) Sample() (Sample, error) {
	f.calls++
	if f.err != nil {
		return Sample{}, f.err
	}
	f.cur.BudgetUsed += f.step
	return f.cur, nil
}
func (f *fakeSampler) Processes() ([]ProcInfo, error) { return f.procs, nil }

func ticks(n int) <-chan time.Time {
	c := make(chan time.Time, n)
	for i := 0; i < n; i++ {
		c <- time.Now()
	}
	return c
}

func TestWatcherStopsAFillOnPurpose(t *testing.T) {
	start := baseSample()
	f := &fakeSampler{cur: start, step: 200 * MiB}
	var seen []Decision
	w := &Watcher{Sampler: f, Start: start, OnDecision: func(d Decision) { seen = append(seen, d) }}
	d := w.Run(context.Background(), ticks(100))
	if d.Action != HealAndStop || d.Status != "budget_stop" {
		t.Fatalf("decision %+v", d)
	}
	// It stopped new work first (65 percent), then healed at 75 percent,
	// well before the budget was full.
	if len(seen) < 2 || seen[0].Action != StopNewWork {
		t.Errorf("decisions: %+v", seen)
	}
	if f.cur.BudgetUsed >= BudgetBytes {
		t.Errorf("the budget was filled: %d", f.cur.BudgetUsed)
	}
}

func TestWatcherBlindStops(t *testing.T) {
	f := &fakeSampler{cur: baseSample(), err: errors.New("proc unreadable")}
	w := &Watcher{Sampler: f, Start: baseSample()}
	if d := w.Run(context.Background(), ticks(3)); d.Status != "watcher_blind" {
		t.Errorf("%+v", d)
	}
}

func TestWatcherEndsWithContext(t *testing.T) {
	f := &fakeSampler{cur: baseSample()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := &Watcher{Sampler: f, Start: baseSample()}
	if d := w.Run(ctx, make(chan time.Time)); d.Action != Continue {
		t.Errorf("%+v", d)
	}
}

func TestWatcherStopsAProcessOver2GiB(t *testing.T) {
	f := &fakeSampler{cur: baseSample(), procs: []ProcInfo{{PID: 9, Name: "kingresd", RSSBytes: 3 * GiB}}}
	w := &Watcher{Sampler: f, Start: baseSample()}
	if d := w.Run(context.Background(), ticks(2)); d.Status != "process_memory" {
		t.Errorf("%+v", d)
	}
}

func goodEnv() map[string]string {
	r := "/mnt/kbudget"
	return map[string]string{"HOME": r + "/home", "TMPDIR": r + "/tmp", "XDG_CACHE_HOME": r + "/cache", "GOCACHE": r + "/gocache",
		"GOTMPDIR": r + "/gotmp", "KINGRES_TEST_ROOT": r + "/test", "PSQL_HISTORY": "/dev/null"}
}

func TestCheckEnv(t *testing.T) {
	if err := CheckEnv(goodEnv(), "/mnt/kbudget"); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"HOME", "TMPDIR", "XDG_CACHE_HOME", "GOCACHE", "GOTMPDIR", "KINGRES_TEST_ROOT", "PSQL_HISTORY"} {
		e := goodEnv()
		delete(e, k)
		if err := CheckEnv(e, "/mnt/kbudget"); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("unset %s: %v", k, err)
		}
	}
	e := goodEnv()
	e["TMPDIR"] = "/tmp"
	if CheckEnv(e, "/mnt/kbudget") == nil {
		t.Errorf("TMPDIR on the virtual disk")
	}
	e = goodEnv()
	e["GOCACHE"] = "/mnt/kbudget/../elsewhere"
	if CheckEnv(e, "/mnt/kbudget") == nil {
		t.Errorf("a path that climbs out of the root")
	}
	e = goodEnv()
	e["HOME"] = "/mnt/kbudget2/home"
	if CheckEnv(e, "/mnt/kbudget") == nil {
		t.Errorf("a sibling directory with the same prefix")
	}
}

func TestCheckCorePattern(t *testing.T) {
	root := "/mnt/kbudget"
	if CheckCorePattern(root+"/cores/core.%p", root, false) != nil {
		t.Errorf("inside the budget")
	}
	if CheckCorePattern("/tmp/core.%p", root, false) == nil {
		t.Errorf("outside the budget")
	}
	if CheckCorePattern("|/usr/lib/wsl/capture-crash %p", root, false) == nil {
		t.Errorf("a pipe without a clean probe")
	}
	if CheckCorePattern("|/usr/lib/wsl/capture-crash %p", root, true) != nil {
		t.Errorf("a pipe with a clean probe")
	}
}

func TestCheckPrefix(t *testing.T) {
	if CheckPrefix("/mnt/kb/pg18-private", "/mnt/kb", true) != nil {
		t.Errorf("private prefix")
	}
	if CheckPrefix("/mnt/kb/pg18-private", "/mnt/kb", false) == nil {
		t.Errorf("no marker")
	}
	if CheckPrefix("/opt/kw-pg19", "/mnt/kb", true) == nil {
		t.Errorf("a shared installation outside the root")
	}
}

func TestDestructiveHostGuard(t *testing.T) {
	listed := []string{"rig1", "rig2"}
	linux := "Linux version 6.8.0-generic (buildd@lcy02) #1 SMP"
	wsl := "Linux version 5.15.153.1-microsoft-standard-WSL2"
	if err := CheckDestructiveHost("rig1", listed, true, linux); err != nil {
		t.Errorf("legitimate rig host: %v", err)
	}
	if CheckDestructiveHost("laptop", listed, true, linux) == nil {
		t.Errorf("unlisted host")
	}
	if CheckDestructiveHost("rig1", listed, false, linux) == nil {
		t.Errorf("no marker")
	}
	if CheckDestructiveHost("rig1", listed, true, wsl) == nil {
		t.Errorf("a copied marker and a listed host must not be enough on WSL")
	}
	if CheckDestructiveHost("rig1", listed, true, "") == nil {
		t.Errorf("unreadable /proc/version")
	}
}

func TestOnlyOwnedProcessesAreSignalled(t *testing.T) {
	o := NewOwned()
	o.Register(100, 5555)
	if err := o.MaySignal(ProcInfo{PID: 100, StartTime: 5555, Name: "postgres"}); err != nil {
		t.Errorf("owned: %v", err)
	}
	if o.MaySignal(ProcInfo{PID: 100, StartTime: 9999, Name: "postgres"}) == nil {
		t.Errorf("reused pid")
	}
	if o.MaySignal(ProcInfo{PID: 101, StartTime: 1, Name: "postgres"}) == nil {
		t.Errorf("not owned")
	}
	o.Register(7, 1)
	for _, n := range []string{"wsl.exe", "WSL.EXE", "systemd", "init", "sshd"} {
		if o.MaySignal(ProcInfo{PID: 7, StartTime: 1, Name: n}) == nil {
			t.Errorf("%s must never be signalled even when registered", n)
		}
	}
	o.Forget(100)
	if o.MaySignal(ProcInfo{PID: 100, StartTime: 5555, Name: "postgres"}) == nil {
		t.Errorf("forgotten")
	}
}

func TestWrap(t *testing.T) {
	out, err := Wrap([]string{"pgbench", "-T", "30"}, 90*time.Second, "0-1")
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(out, " ")
	for _, want := range []string{"timeout --kill-after=10 90", "prlimit --core=0:0", "nice -n 10", "ionice -c 3", "taskset -c 0-1", "pgbench -T 30"} {
		if !strings.Contains(line, want) {
			t.Errorf("%q missing from %q", want, line)
		}
	}
	if strings.Contains(line, "wsl") {
		t.Errorf("the wrapper must never mention wsl")
	}
	if _, err := Wrap(nil, time.Second, "0"); err == nil {
		t.Errorf("empty command")
	}
	if _, err := Wrap([]string{"x"}, 0, "0"); err == nil {
		t.Errorf("no timeout")
	}
	if _, err := Wrap([]string{"x"}, time.Second, ""); err == nil {
		t.Errorf("no cpu set")
	}
}

func pct(f float64) int64 {
	total := float64(BudgetBytes)
	return int64(math.Ceil(f * total))
}
