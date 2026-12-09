// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"strings"
	"testing"
)

// richOutcome is a run that holds the minimum of evidence and nothing wrong.
func richOutcome() *Outcome {
	h := &History{}
	add := func(wl, op string, n int, t OpType) {
		for i := 0; i < n; i++ {
			h.Ops = append(h.Ops, Record{Rec: RecOp, Workload: wl, Op: op, Type: t})
		}
	}
	add(WMono, "write", MinOKRegisterWrites, OK)
	add(WMono, "read", MinOKRegisterReads, OK)
	add(WAppend, "insert", MinOKAppends, OK)
	add(WTwin, "txn", MinOKTwinOrBank, OK)
	add(WBank, "transfer", MinOKTwinOrBank, OK)
	for _, k := range []string{ObsQuiescent, ObsAppendFinal, ObsTwinFinal, ObsBankFinal} {
		h.Obs = append(h.Obs, Record{Rec: RecObs, Kind: k})
	}
	return &Outcome{
		Record:   &RunRecord{Applied: 1, Healed: 1, Entries: []Entry{{Kind: EntryApply, Nemesis: "kill"}}},
		Schedule: &Schedule{Events: []Event{{Nemesis: "kill"}}},
		Check:    &Result{}, Status: StatusComplete, History: h,
	}
}

func TestClassNeedsEvidence(t *testing.T) {
	if cl, why := richOutcome().Class(); cl != "pass" {
		t.Fatalf("a run with the minimum of evidence: %s: %s", cl, why)
	}

	o := richOutcome()
	o.History.Ops = nil // no operation at all
	cl, why := o.Class()
	if cl != "inconclusive" || !strings.Contains(why, "ok register writes 0") || !strings.Contains(why, "ok appends 0") {
		t.Errorf("no ok operations: %s: %s", cl, why)
	}

	o = richOutcome()
	for i := range o.History.Ops {
		o.History.Ops[i].Type = Fail // every operation failed
	}
	if cl, _ := o.Class(); cl != "inconclusive" {
		t.Errorf("no ok operation: %s", cl)
	}

	o = richOutcome()
	o.Record = &RunRecord{}
	cl, why = o.Class()
	if cl != "inconclusive" || !strings.Contains(why, "faults applied 0") {
		t.Errorf("no fault applied: %s: %s", cl, why)
	}

	o = richOutcome()
	o.History.Obs = o.History.Obs[1:] // the quiescent state was not read
	if cl, why := o.Class(); cl != "inconclusive" || !strings.Contains(why, ObsQuiescent) {
		t.Errorf("final observation missing: %s: %s", cl, why)
	}

	o = richOutcome()
	o.History.Ops = o.History.Ops[:MinOKRegisterWrites+MinOKRegisterReads+MinOKAppends+MinOKTwinOrBank] // the bank ops are gone
	o.History.Obs = o.History.Obs[:3]
	if cl, _ := o.Class(); cl != "pass" {
		t.Errorf("a workload that did not run is not required: %s", cl)
	}

	o = richOutcome()
	o.History = nil
	if cl, _ := o.Class(); cl != "inconclusive" {
		t.Errorf("no history: %s", cl)
	}

	// A violation still wins over a lack of evidence.
	o = richOutcome()
	o.Record = &RunRecord{}
	o.Check.Violations = []Violation{{Check: "C3", Kind: "lost_write"}}
	if cl, _ := o.Class(); cl != "fail" {
		t.Errorf("violation: %s", cl)
	}
}

func TestUnappliedClasses(t *testing.T) {
	o := richOutcome()
	o.Schedule.Events = append(o.Schedule.Events, Event{Nemesis: "pause"})
	got := CountEvidence(o).UnappliedClasses()
	if len(got) != 1 || got[0] != "pause" {
		t.Fatalf("%v", got)
	}
}

func TestClassRequiresTheConfiguredWorkloads(t *testing.T) {
	o := richOutcome()
	o.Expected = []string{WAppend, WTwin, WBank}
	if cl, why := o.Class(); cl != "pass" {
		t.Fatalf("%s: %s", cl, why)
	}
	// twin was configured but not one ok twin operation is in the history
	kept := o.History.Ops[:0]
	for _, op := range o.History.Ops {
		if op.Workload != WTwin {
			kept = append(kept, op)
		}
	}
	o.History.Ops = kept
	if cl, why := o.Class(); cl != "inconclusive" || !strings.Contains(why, "ok twin ops 0") {
		t.Errorf("a configured twin workload with no ok ops: %s: %s", cl, why)
	}
}

func TestClassWithoutCheckIsNeverPass(t *testing.T) {
	o := richOutcome()
	o.Check = nil
	if cl, _ := o.Class(); cl != "inconclusive" {
		t.Errorf("%s", cl)
	}
}
