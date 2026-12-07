// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests run against a real cluster of kingresd processes (the lanes pt1 and pt2 of the repository's
// integration script). What they expect of the database depends on the build under test, given by
// KINGRES_AV_EXPECT:
//
//	fractures (the default, kingres-18 and its releases): atomic visibility is not built, so the harness must SEE
//	    fractured reads; a run that sees none proves nothing and fails (the negative controls).
//	none (a build with atomic visibility switched on, P8-3 and later): the harness must see no fractured read.
//
// Everything else (lost writes, aborted reads, duplicates, torn groups) must be absent in both.

var (
	sharedMu sync.Mutex
	shared   = map[string]*Cluster{}
)

func TestMain(m *testing.M) {
	code := m.Run()
	for _, c := range shared {
		c.Destroy()
	}
	os.Exit(code)
}

func expectFractures() bool { return os.Getenv("KINGRES_AV_EXPECT") != "none" }

// waitForReleaseGate waits while a release gate or phase 15 gate of another line runs on this machine (their test
// binaries live in bin-rg* and bin-p15* directories): the 0.2.0 gate has priority over this harness.
func waitForReleaseGate(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Minute)
	for {
		busy := ""
		entries, _ := os.ReadDir("/proc")
		for _, e := range entries {
			b, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
			if err != nil {
				continue
			}
			s := strings.ReplaceAll(string(b), "\x00", " ")
			for _, tag := range []string{"/bin-rg1/", "/bin-rg2/", "/bin-p15a/", "/bin-p15b/"} {
				if strings.Contains(s, tag) {
					busy = tag
				}
			}
		}
		if busy == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a release gate process (%s) still runs after 90 minutes", busy)
		}
		t.Logf("waiting: a release gate process (%s) runs", busy)
		time.Sleep(30 * time.Second)
	}
}

// cluster returns the shared cluster of the spec, forming it on first use.
func cluster(t *testing.T, key string, spec Spec) *Cluster {
	t.Helper()
	if !Available() {
		t.Skip("KINGRESD_BIN and KINGRES_PG_BIN are not set; skipping the cluster test of the harness")
	}
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if c := shared[key]; c != nil {
		c.Use(t)
		return c
	}
	waitForReleaseGate(t)
	spec.Retain = true
	c := Form(t, spec)
	shared[key] = c
	return c
}

// classicOnly fails the test when the report holds a violation other than a fracture (which depends on the build).
func classicOnly(t *testing.T, r Result) {
	t.Helper()
	for _, a := range r.Report.Violations {
		if a.Kind != KFractured {
			t.Errorf("violation %s: %s (history %s)", a.Kind, a.Detail, r.History)
		}
	}
	if r.Quiet != nil {
		t.Errorf("the cluster did not become quiet: %v", r.Quiet)
	}
	if r.Report.Stats.WritesOK == 0 || r.Report.Stats.ReadsOK == 0 || r.Report.Stats.FinalReads != 1 {
		t.Errorf("the run did too little: %+v", r.Report.Stats)
	}
}

// fractureExpectation applies KINGRES_AV_EXPECT.
func fractureExpectation(t *testing.T, r Result) {
	t.Helper()
	n := r.Report.Count(KFractured)
	if expectFractures() && n == 0 {
		t.Errorf("the harness saw no fractured read in %d reads: this build has no atomic visibility, so the harness is not strong enough (history %s)", r.Report.Stats.ReadsOK, r.History)
	}
	if !expectFractures() && n != 0 {
		t.Errorf("%d fractured reads with atomic visibility on (history %s)", n, r.History)
	}
}

// The first acceptance test: against a build without atomic visibility, plain concurrency (no fault) makes a
// cross-group read see a distributed transaction at some groups and not at others, and the harness reports it with a
// rate. The numbers are logged; they are the "negative control" results of the README.
func TestNegativeControlConcurrency(t *testing.T) {
	c := cluster(t, "plain", Spec{Nodes: 3})
	r := c.RunScenario(t, Scenario{Name: "negative-control-concurrency", Config: Config{
		Writers: 6, Readers: 6, Run: EnvSeconds(30 * time.Second), MinParts: 2, MaxParts: 3, RowsPerPart: 1, RetireEvery: 5, Seed: 1,
		ReadWindow: 60, KeysTxs: 8,
	}})
	classicOnly(t, r)
	fractureExpectation(t, r)
	t.Logf("NEGATIVE-CONTROL (concurrency only): %d fractured reads of %d ok reads (rate %.5f), %d distinct transactions, %d ok multi-group writes",
		r.Report.Count(KFractured), r.Report.Stats.ReadsOK, r.Report.Stats.FractureRate, r.Report.Stats.FracturedTxs, r.Report.Stats.MultiGroupWritesOK)
}

// The deterministic form of the negative control: one writer is held between the local commit and the COMMIT PREPARED
// of the others (the fault point after_commit), so its transaction is visible at its origin and in doubt, hence
// invisible, at the other groups for as long as the hold lasts; every cross-group read that includes it is fractured.
func TestNegativeControlHeldInDoubt(t *testing.T) {
	c := cluster(t, "plain", Spec{Nodes: 3})
	hold := &Schedule{Nemeses: []Nemesis{c.HoldInDoubt(0, "after_commit"), c.HoldInDoubt(1, "after_commit")}, Delay: 3 * time.Second, For: 6 * time.Second, Every: 2 * time.Second, Sequential: true}
	r := c.RunScenario(t, Scenario{Name: "negative-control-held", Schedule: hold, Config: Config{
		Writers: 4, Readers: 4, Run: 20 * time.Second, MinParts: 2, MaxParts: 3, WriteInterval: 20 * time.Millisecond, Seed: 2, ReadWindow: 40,
	}})
	classicOnly(t, r)
	fractureExpectation(t, r)
	if expectFractures() && r.Report.Stats.ReadsWithFracture < 5 {
		t.Errorf("a transaction held in doubt for 6 s was seen fractured by only %d reads", r.Report.Stats.ReadsWithFracture)
	}
}

// Nodes and processes are killed, paused and cut off while the workload runs; whatever the build does about
// fractures, nothing may be lost, resurrected, duplicated or torn, and every prepared transaction must be resolved.
// The run must outlast the schedule (it stops when the workload ends): the kill of an instance is healed only after
// kingresd was bounced, which takes about a minute, so a run of 50 s cut the schedule off after two of its five nemeses.
func TestNemesesKillPausePartition(t *testing.T) {
	c := cluster(t, "plain", Spec{Nodes: 3})
	sched := &Schedule{Nemeses: []Nemesis{
		c.KillKingresd(1), c.KillInstance(2), c.PauseInstance(1), c.PauseKingresd(2), c.ControlPartition(2),
	}, Delay: 3 * time.Second, For: 6 * time.Second, Every: 4 * time.Second, Sequential: true}
	r := c.RunScenario(t, Scenario{Name: "nemeses-basic", Schedule: sched, Config: Config{
		Writers: 4, Readers: 4, Run: 150 * time.Second, WriteInterval: 10 * time.Millisecond, ReadInterval: 5 * time.Millisecond, RetireEvery: 6, Seed: 3, OpTimeout: 20 * time.Second,
	}})
	classicOnly(t, r)
	if want := 2 * len(sched.Nemeses); r.Report.Stats.NemesisEvents < want {
		t.Errorf("only %d nemesis events, want a start and a stop of each of the %d nemeses", r.Report.Stats.NemesisEvents, len(sched.Nemeses))
	}
}

// In-doubt two-phase commit at every fault point of the commit protocol: the origin is held there (the transaction
// stays in doubt while others go on), then killed there (recovery must decide it).
func TestInDoubtAtEveryFaultPoint(t *testing.T) {
	c := cluster(t, "plain", Spec{Nodes: 3})
	var ns []Nemesis
	for _, p := range FaultPoints {
		ns = append(ns, c.HoldInDoubt(0, p))
	}
	for _, p := range FaultPoints {
		ns = append(ns, c.KillAtPoint(1, p))
	}
	sched := &Schedule{Nemeses: ns, Delay: 2 * time.Second, For: 2 * time.Second, Every: 2 * time.Second, Sequential: true}
	r := c.RunScenario(t, Scenario{Name: "fault-points", Schedule: sched, QuietWithin: 4 * time.Minute, Config: Config{
		Writers: 4, Readers: 3, Run: 2*time.Minute + 30*time.Second, WriteInterval: 15 * time.Millisecond, Seed: 4, OpTimeout: 30 * time.Second,
	}})
	classicOnly(t, r)
}
