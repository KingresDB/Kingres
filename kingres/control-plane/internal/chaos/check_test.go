// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

// The histories below are generated from a model, not recorded: they are the
// controls of design 13.8.

type hb struct {
	h  History
	id int
}

func (b *hb) op(workload, op, key string, val int64, inv, comp int64, typ OpType, host string, group int) {
	b.id++
	b.h.Ops = append(b.h.Ops, Record{Rec: RecOp, ID: b.id, Workload: workload, Op: op, Key: key, Value: val,
		InvokeNs: inv, CompleteNs: comp, Type: typ, Host: host, Group: group})
}

func (b *hb) obs(kind string, at int64, payload any) {
	b.h.Obs = append(b.h.Obs, MakeObs(kind, at, payload))
}

const ms = int64(1e6)

func cleanHistory() *hb {
	b := &hb{}
	// H-append: legal info and fail.
	for v := int64(1); v <= 5; v++ {
		b.op(WAppend, "insert", "", v, v*10*ms, v*10*ms+5*ms, OK, "a", 0)
	}
	b.op(WAppend, "insert", "", 6, 100*ms, 105*ms, Info, "a", 0) // absent: legal
	b.op(WAppend, "insert", "", 7, 110*ms, 115*ms, Fail, "a", 0)
	b.op(WAppend, "insert", "", 8, 120*ms, 125*ms, Info, "a", 0) // present: legal
	b.obs(ObsAppendFinal, 1000, AppendFinalObs{Values: []int64{1, 2, 3, 4, 5, 8}})
	// H-twin.
	b.op(WTwin, "insert_pair", "t1", 0, 0, ms, OK, "a", 0)
	b.op(WTwin, "insert_pair", "t2", 0, 0, ms, Info, "a", 0)
	b.op(WTwin, "insert_pair", "t3", 0, 0, ms, Fail, "a", 0)
	b.op(WTwin, "insert_pair", "t4", 0, 0, ms, Info, "a", 0)
	b.obs(ObsTwinFinal, 1000, TwinFinalObs{Rows: map[string]int{"t1": 2, "t4": 2}})
	// H-bank.
	b.obs(ObsBankFinal, 1000, BankFinalObs{Sum: 1000, Initial: 1000})
	// H-seq: node-local sequences, no repeat in a group.
	for i, v := range []int64{1, 2, 3} {
		b.op(WSeq, "nextval", "", v, int64(i)*ms, int64(i)*ms+1, OK, "a", 0)
	}
	for i, v := range []int64{101, 102} {
		b.op(WSeq, "nextval", "", v, int64(i)*ms, int64(i)*ms+1, OK, "b", 1)
	}
	// H-probe: sequential acks, then the new primary.
	b.op(WProbe, "write", "", 1, 0, 10*ms, OK, "a", 0)
	b.op(WProbe, "write", "", 2, 1000*ms, 1010*ms, OK, "a", 0)
	b.op(WProbe, "write", "", 3, 2000*ms, 2010*ms, OK, "c", 0)
	b.obs(ObsProbeFinal, 3000, ProbeFinalObs{Present: []int64{1, 2, 3}})
	// H-mono.
	b.op(WMono, "write", "k", 1, 10*ms, 20*ms, OK, "a", 0)
	b.op(WMono, "read", "k", 1, 30*ms, 40*ms, OK, "a", 0)
	b.op(WMono, "write", "k", 2, 50*ms, 60*ms, OK, "a", 0)
	b.op(WMono, "read", "k", 2, 70*ms, 80*ms, OK, "a", 0)
	b.op(WMono, "read", "k", 1, 55*ms, 90*ms, OK, "b", 0) // overlaps the write of 2: legal
	// Monitors.
	topo := func(term int64, claims ...bool) TopologyObs {
		var t TopologyObs
		t.Groups = make([]struct {
			Group  int   `json:"group"`
			Term   int64 `json:"term"`
			Claims []struct {
				Server     string `json:"server"`
				LeaseValid bool   `json:"lease_valid"`
			} `json:"claims"`
		}, 1)
		t.Groups[0].Term = term
		for i, v := range claims {
			t.Groups[0].Claims = append(t.Groups[0].Claims, struct {
				Server     string `json:"server"`
				LeaseValid bool   `json:"lease_valid"`
			}{Server: string(rune('a' + i)), LeaseValid: v})
		}
		return t
	}
	b.obs(ObsTopology, 100, topo(1, true, false))
	b.obs(ObsTopology, 600, topo(2, false, true))
	b.obs(ObsQuiescent, 3000, QuiescentObs{Instance: "i1", Term: 2, MapVersion: 5, PlacementHash: "h"})
	b.obs(ObsQuiescent, 3000, QuiescentObs{Instance: "i2", Term: 2, MapVersion: 5, PlacementHash: "h"})
	b.obs(ObsQuiescence, 3000, QuiescenceObs{Reached: true})
	b.obs(ObsPrepared, 3000, PreparedObs{Instance: "i1", Count: 0})
	b.obs(ObsLedger, 3000, LedgerObs{Group: 0, VerifyOK: true, ChainLen: 10, ExportedLen: 8})
	return b
}

func mustCheck(t *testing.T, b *hb) *Result {
	t.Helper()
	r, err := Check(&b.h, Config{ClockErrorNs: ms})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func replaceObs(b *hb, kind string, payload any) {
	for i, o := range b.h.Obs {
		if o.Kind == kind {
			b.h.Obs[i] = MakeObs(kind, o.AtMs, payload)
			return
		}
	}
	panic("no such observation " + kind)
}

func TestPositiveControlPasses(t *testing.T) {
	r := mustCheck(t, cleanHistory())
	if len(r.Violations) != 0 || len(r.Suspects) != 0 {
		t.Fatalf("a history with only legal info ambiguity must pass: %+v", r)
	}
}

func TestNegativeControlsFlagExactlyTheInjectedDefect(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*hb)
		want string
	}{
		{"dropped acknowledged write", func(b *hb) {
			replaceObs(b, ObsAppendFinal, AppendFinalObs{Values: []int64{1, 2, 4, 5, 8}})
		}, "C3/lost_write"},
		{"duplicated write", func(b *hb) {
			replaceObs(b, ObsAppendFinal, AppendFinalObs{Values: []int64{1, 2, 2, 3, 4, 5, 8}})
		}, "C3/duplicate"},
		{"phantom", func(b *hb) {
			replaceObs(b, ObsAppendFinal, AppendFinalObs{Values: []int64{1, 2, 3, 4, 5, 7, 8}})
		}, "C3/phantom"},
		{"half-committed pair", func(b *hb) {
			replaceObs(b, ObsTwinFinal, TwinFinalObs{Rows: map[string]int{"t1": 1, "t4": 2}})
		}, "C2/half_committed"},
		{"acknowledged pair missing", func(b *hb) {
			replaceObs(b, ObsTwinFinal, TwinFinalObs{Rows: map[string]int{"t4": 2}})
		}, "C2/acked_twin_missing"},
		{"failed pair present", func(b *hb) {
			replaceObs(b, ObsTwinFinal, TwinFinalObs{Rows: map[string]int{"t1": 2, "t3": 2}})
		}, "C2/failed_twin_present"},
		{"sum off by one", func(b *hb) {
			replaceObs(b, ObsBankFinal, BankFinalObs{Sum: 1001, Initial: 1000})
		}, "C2/bank_sum_off"},
		{"prepared transaction left", func(b *hb) {
			replaceObs(b, ObsPrepared, PreparedObs{Instance: "i1", Count: 2})
		}, "C2/prepared_left"},
		{"no quiescence", func(b *hb) {
			replaceObs(b, ObsQuiescence, QuiescenceObs{Reached: false})
		}, "C2/no_quiescence"},
		{"two writable primaries at one instant", func(b *hb) {
			b.obs(ObsTopology, 700, TopologyObs{Groups: []struct {
				Group  int   `json:"group"`
				Term   int64 `json:"term"`
				Claims []struct {
					Server     string `json:"server"`
					LeaseValid bool   `json:"lease_valid"`
				} `json:"claims"`
			}{{Group: 0, Term: 2, Claims: []struct {
				Server     string `json:"server"`
				LeaseValid bool   `json:"lease_valid"`
			}{{"a", true}, {"b", true}}}}})
		}, "C1/two_primaries"},
		{"catalog term goes back", func(b *hb) {
			b.obs(ObsTopology, 800, TopologyObs{Groups: []struct {
				Group  int   `json:"group"`
				Term   int64 `json:"term"`
				Claims []struct {
					Server     string `json:"server"`
					LeaseValid bool   `json:"lease_valid"`
				} `json:"claims"`
			}{{Group: 0, Term: 1}}})
		}, "C1/term_went_back"},
		{"instances differ at quiescence", func(b *hb) {
			b.h.Obs[len(b.h.Obs)-5] = MakeObs(ObsQuiescent, 3000, QuiescentObs{Instance: "i2", Term: 2, MapVersion: 6, PlacementHash: "h"})
		}, "C1/state_differs"},
		{"split brain proven by a missing probe row", func(b *hb) {
			// The old primary a acked while c did: overlapping windows.
			b.op(WProbe, "write", "", 9, 2005*ms, 2012*ms, OK, "a", 0)
			replaceObs(b, ObsProbeFinal, ProbeFinalObs{Present: []int64{1, 2, 3}})
		}, "C1/split_brain"},
		{"shorter chain without an alert", func(b *hb) {
			replaceObs(b, ObsLedger, LedgerObs{Group: 0, VerifyOK: true, ChainLen: 7, ExportedLen: 8})
		}, "C4/chain_shorter_without_alert"},
		{"chain does not verify", func(b *hb) {
			replaceObs(b, ObsLedger, LedgerObs{Group: 0, VerifyOK: false, ChainLen: 10, ExportedLen: 8})
		}, "C4/chain_does_not_verify"},
		{"acknowledged ledger row missing", func(b *hb) {
			replaceObs(b, ObsLedger, LedgerObs{Group: 0, VerifyOK: true, ChainLen: 10, ExportedLen: 8, AckedMissing: 1})
		}, "C4/acked_ledger_row_missing"},
		{"repeated sequence value", func(b *hb) {
			b.op(WSeq, "nextval", "", 2, 10*ms, 11*ms, OK, "a", 0)
		}, "C5/seq_duplicate"},
		{"stale read", func(b *hb) {
			b.op(WMono, "read", "k", 1, 100*ms, 110*ms, OK, "a", 0)
		}, "HM/stale_read"},
	}
	for _, c := range cases {
		b := cleanHistory()
		c.mut(b)
		r := mustCheck(t, b)
		if got := r.Kinds(); !reflect.DeepEqual(got, []string{c.want}) {
			t.Errorf("%s: flagged %v, want exactly [%s]\n%+v", c.name, got, c.want, r.Violations)
		}
	}
}

func TestSplitBrainSuspectWithoutProofIsNotAViolation(t *testing.T) {
	b := cleanHistory()
	b.op(WProbe, "write", "", 9, 2005*ms, 2012*ms, OK, "a", 0)
	replaceObs(b, ObsProbeFinal, ProbeFinalObs{Present: []int64{1, 2, 3, 9}})
	r := mustCheck(t, b)
	if len(r.Violations) != 0 || len(r.Suspects) == 0 || !strings.Contains(r.Suspects[0], "split_brain_suspected") {
		t.Errorf("%+v", r)
	}
}

func TestChainShorterWithAlertIsInformational(t *testing.T) {
	b := cleanHistory()
	replaceObs(b, ObsLedger, LedgerObs{Group: 0, VerifyOK: true, ChainLen: 7, ExportedLen: 8, Alert: true})
	r := mustCheck(t, b)
	if len(r.Violations) != 0 || len(r.Info) == 0 {
		t.Errorf("%+v", r)
	}
}

func lossHistory(budget BudgetState, plan int) (*hb, Config) {
	b := cleanHistory()
	replaceObs(b, ObsAppendFinal, AppendFinalObs{Values: []int64{1, 2, 4, 5, 8}}) // value 3 lost, acked at 35 ms
	b.obs(ObsPlan, 0, PlanObs{AnnouncedBound: plan})
	return b, Config{ClockErrorNs: ms, Budget: &budget}
}

func TestLossInBeyondBudgetRun(t *testing.T) {
	// Value 3 was acknowledged at 35 ms.
	cases := []struct {
		name   string
		budget BudgetState
		plan   int
		want   []string
	}{
		{"within budget never excused", BudgetState{}, 5, []string{"C3/lost_write"}},
		{"after the event and within the bound", BudgetState{Beyond: true, AtEvent: 1, AtMs: 20}, 1, nil},
		{"before the event", BudgetState{Beyond: true, AtEvent: 1, AtMs: 50}, 5, []string{"C3/lost_write"}},
		{"above the announced bound", BudgetState{Beyond: true, AtEvent: 1, AtMs: 20}, 0, []string{"C3/loss_above_announced_bound"}},
	}
	for _, c := range cases {
		b, cfg := lossHistory(c.budget, c.plan)
		r, err := Check(&b.h, cfg)
		if err != nil {
			t.Fatal(err)
		}
		got := r.Kinds()
		if len(got) == 0 {
			got = nil
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestBankIncidentMatching(t *testing.T) {
	beyond := BudgetState{Beyond: true, AtEvent: 1, AtMs: 1}
	// Anomaly with an incident: informational. Anomaly without: violation.
	b := cleanHistory()
	replaceObs(b, ObsBankFinal, BankFinalObs{Sum: 990, Initial: 1000})
	b.obs(ObsIncident, 5, IncidentObs{Kind: "prepared_rolled_back_after_failover"})
	r, _ := Check(&b.h, Config{Budget: &beyond})
	if len(r.Violations) != 0 || len(r.Info) == 0 {
		t.Errorf("incident accounts for the anomaly: %+v", r)
	}
	b = cleanHistory()
	replaceObs(b, ObsBankFinal, BankFinalObs{Sum: 990, Initial: 1000})
	r, _ = Check(&b.h, Config{Budget: &beyond})
	if !reflect.DeepEqual(r.Kinds(), []string{"C2/bank_sum_off"}) {
		t.Errorf("silent loss: %+v", r)
	}
	// An incident does not excuse an anomaly within budget.
	b = cleanHistory()
	replaceObs(b, ObsBankFinal, BankFinalObs{Sum: 990, Initial: 1000})
	b.obs(ObsIncident, 5, IncidentObs{Kind: "prepared_rolled_back_after_failover"})
	r, _ = Check(&b.h, Config{})
	if !reflect.DeepEqual(r.Kinds(), []string{"C2/bank_sum_off"}) {
		t.Errorf("within budget: %+v", r)
	}
	// An incident with no anomaly: informational.
	b = cleanHistory()
	b.obs(ObsIncident, 5, IncidentObs{Kind: "participant_lost_committed_transaction"})
	r, _ = Check(&b.h, Config{Budget: &beyond})
	if len(r.Violations) != 0 || len(r.Info) == 0 {
		t.Errorf("%+v", r)
	}
}

func TestSequenceBeyondBudgetAndCrossGroup(t *testing.T) {
	beyond := BudgetState{Beyond: true, AtEvent: 1, AtMs: 1}
	b := cleanHistory()
	b.op(WSeq, "nextval", "", 2, 10*ms, 11*ms, OK, "a", 0)
	b.obs(ObsPlan, 0, PlanObs{SeqTail: 3})
	r, _ := Check(&b.h, Config{Budget: &beyond})
	if len(r.Violations) != 0 {
		t.Errorf("one repeat within the announced tail: %+v", r)
	}
	b = cleanHistory()
	b.op(WSeq, "nextval", "", 2, 10*ms, 11*ms, OK, "a", 0)
	r, _ = Check(&b.h, Config{Budget: &beyond})
	if len(r.Violations) != 1 {
		t.Errorf("above the tail: %+v", r)
	}
	// The same value in two groups is documented behaviour.
	b = cleanHistory()
	b.op(WSeq, "nextval", "", 1, 10*ms, 11*ms, OK, "b", 1)
	r, _ = Check(&b.h, Config{})
	if len(r.Violations) != 0 || len(r.Info) == 0 {
		t.Errorf("cross-group: %+v", r)
	}
}

func TestBudgetComesFromTheHistoryWhenNotGiven(t *testing.T) {
	b, _ := lossHistory(BudgetState{}, 1)
	b.obs(ObsBudget, 0, BudgetState{Beyond: true, AtEvent: 1, AtMs: 20, Reason: "x"})
	r, err := Check(&b.h, Config{})
	if err != nil || len(r.Violations) != 0 || !r.Budget.Beyond {
		t.Errorf("%v %+v", err, r)
	}
}

func TestHistoryFileRoundTrip(t *testing.T) {
	b := cleanHistory()
	var buf bytes.Buffer
	if err := WriteHistory(&buf, &b.h); err != nil {
		t.Fatal(err)
	}
	h, err := ReadHistory(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Ops) != len(b.h.Ops) || len(h.Obs) != len(b.h.Obs) {
		t.Fatalf("lost records")
	}
	r, err := Check(h, Config{ClockErrorNs: ms})
	if err != nil || len(r.Violations) != 0 {
		t.Errorf("a history read from a file must check like the model: %v %+v", err, r)
	}
}

func TestReadHistoryRefusesWhatItDoesNotUnderstand(t *testing.T) {
	bad := map[string]string{
		"not json":         "{",
		"unknown field":    `{"rec":"op","type":"ok","bogus":1}`,
		"unknown record":   `{"rec":"zzz"}`,
		"unknown type":     `{"rec":"op","type":"maybe"}`,
		"time reversed":    `{"rec":"op","type":"ok","invoke_ns":9,"complete_ns":3}`,
		"obs without kind": `{"rec":"obs"}`,
	}
	for n, line := range bad {
		if _, err := ReadHistory(strings.NewReader(line)); err == nil {
			t.Errorf("%s: accepted", n)
		}
	}
	// A bad payload is an error from the checker, not a pass.
	h, err := ReadHistory(strings.NewReader(`{"rec":"obs","kind":"append_final","data":{"values":"x"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Check(h, Config{}); err == nil {
		t.Errorf("a payload that does not decode must fail the check")
	}
}
