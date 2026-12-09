// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"fmt"
	"sort"
	"strings"
)

// The minimum of evidence that a run must hold before it may be called a pass
// (design 12.9, "a pass needs evidence"). A checker that finds no violation
// in an empty history, or in a run in which no fault was ever applied, has
// proved nothing; such a run is inconclusive, never a pass.
//
// The numbers are far below what a healthy 3-minute run produces (thousands of
// operations of each workload, see the first campaign) and far above what a
// dead client or a cluster that never formed produces (zero or a handful). A
// threshold is a floor against vacuity, not a quality bar.
const (
	// MinOKRegisterWrites and MinOKRegisterReads: the register history (H-mono)
	// is what the linearizability check and HM look at; with fewer ok writes
	// or reads than this, a stale or lost value cannot show.
	MinOKRegisterWrites = 20
	MinOKRegisterReads  = 20
	// MinOKAppends: H-append is read back at the end (C3); fewer acknowledged
	// inserts than this cannot show a lost acknowledged write.
	MinOKAppends = 20
	// MinOKTwinOrBank: H-twin and H-bank check atomicity across groups (C4,
	// C5); a run that completed fewer ok transactions than this of a workload
	// that ran did not exercise the cross-group commit.
	MinOKTwinOrBank = 10
	// MinFaultsApplied: a chaos run in which no fault was applied is a load
	// test.
	MinFaultsApplied = 1
)

// Evidence is what a run holds, counted from its history and its record.
type Evidence struct {
	OKRegisterWrites, OKRegisterReads int
	OKByWorkload                      map[string]int // ok operations of the suite workloads
	Applied                           int
	AppliedByNemesis                  map[NemesisID]int
	PlannedNemeses                    []NemesisID // distinct classes of the schedule, sorted
}

// CountEvidence reads the evidence of an outcome. History and record may be
// nil: the counts are then zero.
func CountEvidence(o *Outcome) Evidence {
	e := Evidence{OKByWorkload: map[string]int{}, AppliedByNemesis: map[NemesisID]int{}}
	if o.History != nil {
		for _, op := range o.History.Ops {
			if op.Type != OK {
				continue
			}
			if op.Workload == WMono {
				switch op.Op {
				case "write":
					e.OKRegisterWrites++
				case "read":
					e.OKRegisterReads++
				}
				continue
			}
			e.OKByWorkload[op.Workload]++
		}
	}
	if o.Record != nil {
		e.Applied = o.Record.Applied
		for _, en := range o.Record.Entries {
			if en.Kind == EntryApply {
				e.AppliedByNemesis[en.Nemesis]++
			}
		}
	}
	if o.Schedule != nil {
		seen := map[NemesisID]bool{}
		for _, ev := range o.Schedule.Events {
			if !seen[ev.Nemesis] {
				seen[ev.Nemesis] = true
				e.PlannedNemeses = append(e.PlannedNemeses, ev.Nemesis)
			}
		}
		sort.Slice(e.PlannedNemeses, func(i, j int) bool { return e.PlannedNemeses[i] < e.PlannedNemeses[j] })
	}
	return e
}

// UnappliedClasses lists the planned nemesis classes of which no fault was
// applied (a skipped event is legitimate, for instance a target that was not
// there; the list is for the summary, not a gate).
func (e Evidence) UnappliedClasses() []NemesisID {
	var out []NemesisID
	for _, n := range e.PlannedNemeses {
		if e.AppliedByNemesis[n] == 0 {
			out = append(out, n)
		}
	}
	return out
}

// missingEvidence lists what the run lacks of the minimum, empty when it holds enough.
// A suite workload with no operation at all in the history is not required (it
// did not run); the register and the append workloads always are.
func (o *Outcome) missingEvidence() []string {
	e := CountEvidence(o)
	var m []string
	if o.History == nil {
		return []string{"no history"}
	}
	if e.OKRegisterWrites < MinOKRegisterWrites {
		m = append(m, fmt.Sprintf("ok register writes %d < %d", e.OKRegisterWrites, MinOKRegisterWrites))
	}
	if e.OKRegisterReads < MinOKRegisterReads {
		m = append(m, fmt.Sprintf("ok register reads %d < %d", e.OKRegisterReads, MinOKRegisterReads))
	}
	// What is required is what the RunConfig configured (Outcome.Expected, set by
	// Execute), not what the history happens to hold: a configured twin or bank
	// workload with no ok operation is a lack of evidence. An Outcome built
	// without Expected (a test) falls back to the workloads seen in the history.
	ran := map[string]bool{}
	if o.Expected != nil {
		for _, wl := range o.Expected {
			ran[wl] = true
		}
	} else {
		for _, op := range o.History.Ops {
			ran[op.Workload] = true
		}
	}
	if n := e.OKByWorkload[WAppend]; n < MinOKAppends && (o.Expected == nil || ran[WAppend]) {
		m = append(m, fmt.Sprintf("ok appends %d < %d", n, MinOKAppends))
	}
	for _, wl := range []string{WTwin, WBank} {
		if ran[wl] && e.OKByWorkload[wl] < MinOKTwinOrBank {
			m = append(m, fmt.Sprintf("ok %s ops %d < %d", wl, e.OKByWorkload[wl], MinOKTwinOrBank))
		}
	}
	if e.Applied < MinFaultsApplied {
		m = append(m, fmt.Sprintf("faults applied %d < %d", e.Applied, MinFaultsApplied))
	}
	have := map[string]bool{}
	for _, ob := range o.History.Obs {
		have[ob.Kind] = true
	}
	if !have[ObsQuiescent] {
		m = append(m, "final observation "+ObsQuiescent+" missing")
	}
	for wl, kind := range finalOf {
		if ran[wl] && !have[kind] {
			m = append(m, "final observation "+kind+" missing")
		}
	}
	sort.Strings(m)
	return m
}

// evidenceWhy words the reason of an inconclusive run.
func evidenceWhy(m []string) string {
	return "not enough evidence for a pass: " + strings.Join(m, "; ")
}
