// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"reflect"
	"testing"
)

func TestEmptyHistoryIsRefused(t *testing.T) {
	r, err := Check(&History{}, Config{})
	if err != nil || !reflect.DeepEqual(r.Kinds(), []string{"INPUT/empty_history"}) {
		t.Fatalf("%v %v", err, r)
	}
}

// A driver that died before it wrote the end of a workload must not pass.
func TestMissingFinalObservationIsAViolation(t *testing.T) {
	cases := map[string]string{
		ObsAppendFinal: "append", ObsTwinFinal: "twin", ObsProbeFinal: "probe", ObsLedger: "ledger", ObsQuiescence: "quiescence",
	}
	for kind, name := range cases {
		b := cleanHistory()
		var keep []Record
		for _, o := range b.h.Obs {
			if o.Kind != kind {
				keep = append(keep, o)
			}
		}
		b.h.Obs = keep
		if kind == ObsLedger {
			b.op(WLedger, "insert", "", 1, 0, ms, OK, "a", 0)
		}
		r := mustCheck(t, b)
		found := false
		for _, k := range r.Kinds() {
			if k == "INPUT/missing_observation" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: removing %q was not noticed: %v", name, kind, r.Kinds())
		}
	}
}

func TestBankWithOperationsNeedsItsFinalSum(t *testing.T) {
	b := cleanHistory()
	b.op(WBank, "transfer", "a1", 5, 0, ms, OK, "a", 0)
	var keep []Record
	for _, o := range b.h.Obs {
		if o.Kind != ObsBankFinal {
			keep = append(keep, o)
		}
	}
	b.h.Obs = keep
	if r := mustCheck(t, b); len(r.Violations) == 0 {
		t.Fatal("a bank workload with no final sum passed")
	}
}

func TestCoverageIsInTheVerdict(t *testing.T) {
	r := mustCheck(t, cleanHistory())
	if r.Coverage.Ops == 0 || r.Coverage.Observations == 0 || r.Coverage.OpsByWorkload[WMono] == 0 {
		t.Fatalf("%+v", r.Coverage)
	}
	if len(r.Coverage.NotRun) == 0 {
		t.Fatalf("linearizability was not requested and must be listed as not run: %+v", r.Coverage)
	}
	r, _ = Check(&cleanHistory().h, Config{Linearizable: true})
	for _, c := range r.Coverage.NotRun {
		if len(c) >= 2 && c[:2] == "HL" {
			t.Fatalf("HL listed as not run although requested: %v", r.Coverage.NotRun)
		}
	}
	var hl bool
	for _, c := range r.Coverage.Checks {
		hl = hl || c == "HL"
	}
	if !hl {
		t.Fatal("HL not listed as run")
	}
}
