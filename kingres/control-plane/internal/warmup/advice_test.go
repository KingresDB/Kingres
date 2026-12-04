// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

const gib = int64(1) << 30

func par() AdviceParams {
	return AdviceParams{Calc: instance.DefaultCalcParams(), BudgetPercent: 50}
}

// inst is an instance of a server that runs balanced with the whole quota (no share), as every existing server does.
func inst(id int, quotaMB int, demand int64) AdviceInstance {
	sb := int64(quotaMB/4) * mibBytes
	return AdviceInstance{ID: id, Role: "primary", DemandBytes: demand, SharedBuffersBytes: sb, WorkMemMB: 4, MaintenanceWorkMemMB: min(quotaMB/16, 2048), MaxConnections: 100, QuotaMB: quotaMB, Fingerprint: "f"}
}

func server(physGiB int64, ins ...AdviceInstance) AdviceServer {
	return AdviceServer{ServerID: "s1", Reachable: true, PhysicalBytes: physGiB * gib, Profile: instance.ProfileBalanced, BudgetPercent: 50, CeilingPercent: 50, Instances: ins}
}

func reasons(a ServerAdvice) []string {
	var out []string
	for _, c := range a.CannotFit {
		out = append(out, c.Reason)
	}
	return out
}

func has(a ServerAdvice, reason string) bool {
	for _, r := range reasons(a) {
		if r == reason {
			return true
		}
	}
	return false
}

// The worked example of the design: 64 GiB, one instance with the quota of the machine, a warm set of 14 GiB does not fit with balanced (it would
// need a share of 112 GiB), and a warm set of 11 GiB fits with cache (the share is the 57.6 GiB the server can give, a pool of 23 GiB).
func TestAdviceWorkedExampleOneInstance(t *testing.T) {
	p := par()
	a := AdviseServer(server(64, inst(1, 65536, 14*gib)), p)
	if a.CanFit || !has(a, CannotPhysical) {
		t.Fatalf("14 GiB with balanced must not fit: %v", reasons(a))
	}
	p.Profile = instance.ProfileCache
	if a = AdviseServer(server(64, inst(1, 65536, 14*gib)), p); a.CanFit {
		t.Fatalf("14 GiB does not fit even with cache: %v", reasons(a))
	}
	a = AdviseServer(server(64, inst(1, 65536, 11*gib)), p)
	if !a.CanFit {
		t.Fatalf("11 GiB with cache fits: %v", reasons(a))
	}
	if a.Proposed.QuotaMegabytes != 58982 || *a.Proposed.Instances[0].ShareMegabytes != 58982 || a.Proposed.Instances[0].SharedBuffersBytes != 23592*mibBytes {
		t.Fatalf("proposal: %+v", a.Proposed)
	}
	if len(a.Lowered) != 0 || !a.NeedsRestart || a.Proposed.Profile != "cache" {
		t.Fatalf("lowered=%v restart=%v", a.Lowered, a.NeedsRestart)
	}
}

// Three instances with the whole quota each take 48 GiB of 64: the first advice divides, lists every lowered instance and still fits.
func TestTheFirstAdviceDividesAndListsWhatItLowers(t *testing.T) {
	a := AdviseServer(server(64, inst(1, 65536, 0), inst(2, 65536, 0), inst(3, 65536, 0)), par())
	if !a.CanFit {
		t.Fatalf("%v", reasons(a))
	}
	if len(a.Lowered) != 3 {
		t.Fatalf("three instances are lowered: %+v", a.Lowered)
	}
	for _, in := range a.Proposed.Instances {
		if *in.ShareMegabytes != 19660 {
			t.Fatalf("an equal division of 90 percent of 64 GiB: %d", *in.ShareMegabytes)
		}
	}
	if a.Calculation.After.TakenBytes >= a.Calculation.Now.TakenBytes || a.Calculation.AboveCeilingNow != true {
		t.Fatalf("calculation: %+v", a.Calculation)
	}
}

// The instance that needs more takes what it needs and the others divide the rest (the water filling).
func TestTheInstanceThatNeedsMoreIsSetAsideFirst(t *testing.T) {
	// A pool of 10 GiB for instance 1 (a demand of 5 GiB) needs a share of 40 GiB with balanced.
	a := AdviseServer(server(64, inst(1, 65536, 5*gib), inst(2, 65536, 0), inst(3, 65536, 0)), par())
	if !a.CanFit {
		t.Fatalf("%v", reasons(a))
	}
	got := map[int]int{}
	for _, in := range a.Proposed.Instances {
		got[in.InstanceID] = *in.ShareMegabytes
	}
	if got[1] != 40960 || got[2] != (58982-40960)/2 || got[3] != got[2] {
		t.Fatalf("shares %v", got)
	}
}

// A server that has shares never has one lowered by an advice; one that needs more is raised.
func TestAServerWithSharesIsNeverLowered(t *testing.T) {
	in := inst(1, 16384, 0)
	in.ShareMB, in.SharedBuffersBytes = 16384, 4096*mibBytes
	a := AdviseServer(server(64, in), par())
	if !a.CanFit || a.NeedsRestart || len(a.Lowered) != 0 || *a.Proposed.Instances[0].ShareMegabytes != 16384 {
		t.Fatalf("nothing is warm: nothing changes: %+v %v", a.Proposed, a.Changes)
	}
	in.DemandBytes = 4 * gib // a pool of 8 GiB: a share of 32 GiB with balanced
	a = AdviseServer(server(64, in), par())
	if !a.CanFit || *a.Proposed.Instances[0].ShareMegabytes != 32768 || a.Proposed.QuotaMegabytes != 32768 || len(a.Lowered) != 0 {
		t.Fatalf("raised: %+v", a.Proposed)
	}
}

func TestAdviceCannotFitReasons(t *testing.T) {
	sv := server(64, inst(1, 65536, 0))
	sv.Reachable = false
	if a := AdviseServer(sv, par()); a.CanFit || !has(a, CannotUnreach) {
		t.Fatalf("unreachable: %v", reasons(a))
	}
	sv = server(64, inst(1, 65536, 0))
	sv.Overrides = []string{"shared_buffers"}
	if a := AdviseServer(sv, par()); a.CanFit || !has(a, CannotOverride) {
		t.Fatalf("override: %v", reasons(a))
	}
	// One instance that needs more than the ceiling can ever give: no profile helps.
	sv = server(64, inst(1, 65536, 20*gib))
	p := par()
	p.Profile = instance.ProfileCache
	a := AdviseServer(sv, p)
	if a.CanFit || !has(a, CannotSingle) || !has(a, CannotPhysical) {
		t.Fatalf("single: %v", reasons(a))
	}
	// A ceiling the administrator lowered binds: a pool of 8 GiB is over 10 percent of 64 GiB.
	sv = server(64, inst(1, 65536, 4*gib))
	sv.CeilingPercent = 10
	if a = AdviseServer(sv, par()); a.CanFit || !has(a, CannotSingle) {
		t.Fatalf("ceiling: %v", reasons(a))
	}
}

// reset: the shares go, the quota stays, and nothing is lowered below what the quota gives.
func TestAdviceReset(t *testing.T) {
	in := inst(1, 16384, 0)
	in.ShareMB, in.SharedBuffersBytes = 8192, 2048*mibBytes
	p := par()
	p.Reset = true
	a := AdviseServer(server(64, in), p)
	if !a.CanFit || a.Proposed.QuotaMegabytes != 16384 || a.Proposed.Instances[0].ShareMegabytes != nil || a.Proposed.Instances[0].SharedBuffersBytes != 4096*mibBytes {
		t.Fatalf("%+v", a.Proposed)
	}
}

// The revision names every input: a changed setting, a larger table or another parameter is another revision; a size that moves inside one MiB is not.
func TestRevisionNamesTheInputs(t *testing.T) {
	base := []AdviceServer{server(64, inst(1, 65536, 5*gib))}
	r0 := Revision(base, par())
	same := []AdviceServer{server(64, inst(1, 65536, 5*gib-10))}
	if Revision(same, par()) != r0 {
		t.Fatal("a size inside the same MiB changed the revision")
	}
	if Revision([]AdviceServer{server(64, inst(1, 65536, 6*gib))}, par()) == r0 {
		t.Fatal("a larger table kept the revision")
	}
	f := server(64, inst(1, 65536, 5*gib))
	f.Instances[0].Fingerprint = "g"
	if Revision([]AdviceServer{f}, par()) == r0 {
		t.Fatal("a changed setting kept the revision")
	}
	o := server(64, inst(1, 65536, 5*gib))
	o.Overrides = []string{"work_mem"}
	if Revision([]AdviceServer{o}, par()) == r0 {
		t.Fatal("an override kept the revision")
	}
	p := par()
	p.Profile = instance.ProfileCache
	if Revision(base, p) == r0 {
		t.Fatal("another profile kept the revision")
	}
}

func TestTheSummaryAndTheIds(t *testing.T) {
	a := Advise([]AdviceServer{server(64, inst(1, 65536, 14*gib))}, par(), time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	if a.AdviceID == "" || a.Revision == "" || len(a.Servers) != 1 || a.Summary == "" {
		t.Fatalf("%+v", a)
	}
	if Advise(nil, par(), time.Now()).Summary == "" {
		t.Fatal("no summary for no server")
	}
}
