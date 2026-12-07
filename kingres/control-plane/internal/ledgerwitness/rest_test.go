// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

func TestAddValidation(t *testing.T) {
	e := newEnv(t)
	w := newFakeWitness(t, "w1", 21, e.clk, e.pub.signer.Public(), e.pub.log.Origin)
	good := api.LedgerWitnessCreate{Name: "w1", SubmissionURL: "https://w1.example.net/witness/", VKey: w.vkey()}
	mod := func(f func(c *api.LedgerWitnessCreate)) api.LedgerWitnessCreate { c := good; f(&c); return c }
	for name, in := range map[string]api.LedgerWitnessCreate{
		"empty name":      mod(func(c *api.LedgerWitnessCreate) { c.Name = "" }),
		"long name":       mod(func(c *api.LedgerWitnessCreate) { c.Name = strings.Repeat("n", 64) }),
		"control in name": mod(func(c *api.LedgerWitnessCreate) { c.Name = "a\nb" }),
		"plain http":      mod(func(c *api.LedgerWitnessCreate) { c.SubmissionURL = "http://w1.example.net" }),
		"http to a name":  mod(func(c *api.LedgerWitnessCreate) { c.SubmissionURL = "http://localhost:1" }),
		"a scheme":        mod(func(c *api.LedgerWitnessCreate) { c.SubmissionURL = "ftp://w1.example.net" }),
		"user info":       mod(func(c *api.LedgerWitnessCreate) { c.SubmissionURL = "https://u:p@w1.example.net" }),
		"a query":         mod(func(c *api.LedgerWitnessCreate) { c.SubmissionURL = "https://w1.example.net/?a=b" }),
		"no host":         mod(func(c *api.LedgerWitnessCreate) { c.SubmissionURL = "https:///x" }),
		"bad monitor url": mod(func(c *api.LedgerWitnessCreate) { m := "http://w1.example.net"; c.MonitorURL = &m }),
		"not a vkey":      mod(func(c *api.LedgerWitnessCreate) { c.VKey = "nonsense" }),
		"another key type": mod(func(c *api.LedgerWitnessCreate) {
			c.VKey = "w1+00000000+BgAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		}),
		"a flipped key id":  mod(func(c *api.LedgerWitnessCreate) { c.VKey = strings.Replace(c.VKey, "+", "+f", 1)[:len(c.VKey)] }),
		"operator too long": mod(func(c *api.LedgerWitnessCreate) { c.Operator = strings.Repeat("o", 201) }),
	} {
		if _, err := e.svc.Add(bg, "admin", in); !isProblem(err, "validation_failed") {
			t.Errorf("%s: %v", name, err)
		}
	}
	made, err := e.svc.Add(bg, "admin", good)
	if err != nil {
		t.Fatal(err)
	}
	if made.SubmissionURL != "https://w1.example.net/witness" || made.Status != "never" || made.Enabled {
		t.Fatalf("%+v", made)
	}
	// a name in use, and a key in use under another name
	if _, err := e.svc.Add(bg, "admin", good); !isProblem(err, "already_exists") {
		t.Errorf("same name: %v", err)
	}
	if _, err := e.svc.Add(bg, "admin", mod(func(c *api.LedgerWitnessCreate) { c.Name = "w1b" })); !isProblem(err, "already_exists") {
		t.Errorf("same key: %v", err)
	}
	// a follower holds no term
	f, _ := New(Config{Store: e.store, Pub: e.pub.store, Term: func() (scheduler.Term, bool) { return 0, false }})
	if _, err := f.Add(bg, "admin", mod(func(c *api.LedgerWitnessCreate) { c.Name = "w9" })); !isProblem(err, "service_unavailable") {
		t.Errorf("a follower: %v", err)
	}
}

func TestPolicyRulesAtTheAPI(t *testing.T) {
	e := newEnv(t)
	var ids []int64
	for i, n := range []string{"w1", "w2", "w3", "w4"} {
		_, r := e.add(n, byte(31+i), true)
		ids = append(ids, r.ID)
	}
	set := func(k int, f *int) error {
		_, err := e.svc.UpdateSettings(bg, api.LedgerWitnessSettingsUpdate{Threshold: ptr(k), AssumedColluding: f})
		return err
	}
	// k <= n/2 is refused: two disjoint quorums exist
	for _, k := range []int{1, 2} {
		if err := set(k, nil); !isProblem(err, "ledger_witness_policy_invalid") {
			t.Errorf("k=%d of 4: %v", k, err)
		}
	}
	if err := set(3, nil); err != nil {
		t.Fatal(err)
	}
	if err := set(3, ptr(2)); !isProblem(err, "ledger_witness_policy_invalid") {
		t.Errorf("2k-n=2 is not above f=2: %v", err)
	}
	if err := set(3, ptr(1)); err != nil {
		t.Fatal(err)
	}
	// out of range
	for _, in := range []api.LedgerWitnessSettingsUpdate{{Threshold: ptr(-1)}, {Threshold: ptr(29)}, {MaxCosignatureAgeSeconds: ptr(59)}, {MaxCosignatureSkewSeconds: ptr(0)}} {
		if _, err := e.svc.UpdateSettings(bg, in); !isProblem(err, "validation_failed") {
			t.Errorf("%+v: %v", in, err)
		}
	}
	// a fifth witness makes 3 of 5 valid (6 > 5) but f=1 needs 2k-n=1 > 1: refused
	w5 := newFakeWitness(t, "w5", 36, e.clk, e.pub.signer.Public(), e.pub.log.Origin)
	if _, err := e.svc.Add(bg, "admin", api.LedgerWitnessCreate{Name: "w5", SubmissionURL: w5.srv.URL, VKey: w5.vkey(), Enabled: true}); !isProblem(err, "ledger_witness_policy_invalid") {
		t.Errorf("enabling a witness that breaks the policy: %v", err)
	}
	// added disabled it is fine, and enabling it is refused
	made, err := e.svc.Add(bg, "admin", api.LedgerWitnessCreate{Name: "w5", SubmissionURL: w5.srv.URL, VKey: w5.vkey()})
	if err != nil {
		t.Fatal(err)
	}
	on := true
	if _, err := e.svc.Update(bg, made.ID, api.LedgerWitnessUpdate{Enabled: &on}); !isProblem(err, "ledger_witness_policy_invalid") {
		t.Errorf("%v", err)
	}
	// removing witnesses below the threshold is allowed and shows in the summary
	for _, id := range ids[:2] {
		if err := e.svc.Remove(bg, id); err != nil {
			t.Fatal(err)
		}
	}
	list, _ := e.svc.List(bg)
	if list.Summary.PolicyValid || list.Summary.PolicyError == nil || list.Summary.Enabled != 2 {
		t.Fatalf("%+v", list.Summary)
	}
	// no threshold, no policy
	if err := set(0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Policy(bg); !isProblem(err, "ledger_witness_policy_invalid") {
		t.Errorf("a policy without a threshold: %v", err)
	}
}

func TestPolicyDocumentIsWhatTheVerifierReads(t *testing.T) {
	e := newEnv(t)
	for i, n := range []string{"w1", "w2", "w3"} {
		_, r := e.add(n, byte(41+i), true)
		if i == 0 {
			ind := true
			if _, err := e.svc.Update(bg, r.ID, api.LedgerWitnessUpdate{IndependentOfLogOperator: &ind, Operator: strp("Example Org")}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := e.svc.UpdateSettings(bg, api.LedgerWitnessSettingsUpdate{Threshold: ptr(3), MaxCosignatureAgeSeconds: ptr(7200)}); err != nil {
		t.Fatal(err)
	}
	p, err := e.svc.Policy(bg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Member, `"witness_policy": {`) || p.Note == "" {
		t.Fatalf("%+v", p)
	}
	for _, want := range []string{`"threshold": 3`, `"max_cosignature_age": "7200s"`, `"independent_of_log_operator": true`, `"operator": "Example Org"`, `"name": "w1"`} {
		if !strings.Contains(p.Member, want) {
			t.Errorf("missing %s in %s", want, p.Member)
		}
	}
	list, _ := e.svc.List(bg)
	if list.Summary.Enabled != 3 || list.Summary.Independent != 1 || !list.Summary.PolicyValid || list.Summary.Statement == "" {
		t.Fatalf("%+v", list.Summary)
	}
}

func strp(s string) *string { return &s }

func TestUpdateAndRevisionConflicts(t *testing.T) {
	e := newEnv(t)
	_, r := e.add("w1", 21, false)
	name := "renamed"
	out, err := e.svc.Update(bg, r.ID, api.LedgerWitnessUpdate{Name: &name, MonitorURL: strp("https://mon.example.net/m")})
	if err != nil || out.Name != "renamed" || out.MonitorURL == nil || *out.MonitorURL != "https://mon.example.net/m" {
		t.Fatalf("%+v %v", out, err)
	}
	out, err = e.svc.Update(bg, r.ID, api.LedgerWitnessUpdate{MonitorURL: strp("")})
	if err != nil || out.MonitorURL != nil {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := e.svc.Update(bg, 99, api.LedgerWitnessUpdate{Name: &name}); !isProblem(err, "not_found") {
		t.Errorf("%v", err)
	}
	// the store refuses a write of a row that changed meanwhile
	row, _ := e.store.Witness(bg, r.ID)
	if _, err := e.store.Update(bg, 1, row, row.Revision-1); !errors.Is(err, ErrConflict) {
		t.Errorf("%v", err)
	}
}
