// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package registry

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// The golden vectors tie the consensus rules to the code. The decisions of the registry are those of package witness of the verifier module, which
// is changed for other reasons than the notary; validators built from different commits would compute different application hashes and the network
// would halt. This test applies one fixed sequence of transactions (every kind, with accepted and refused ones) and compares the code of every result
// and the state hash after it with testdata/golden.json. If a change of the witness library or of this package alters any of them, the test fails
// until the change is made on purpose: change RulesVersion, regenerate the file (KINGRES_UPDATE_GOLDEN=1 go test ./registry -run Golden) and upgrade
// the validators together.

// goldenMinSteps is the number of steps of the first rule set. Raise it when steps are added.
const goldenMinSteps = 21

type goldenStep struct {
	Name string `json:"name"`
	Code uint32 `json:"code"`
	Kind string `json:"kind"`
	Hash string `json:"hash"`
}

type goldenFile struct {
	Rules string       `json:"rules"`
	Steps []goldenStep `json:"steps"`
}

func goldenRun(t *testing.T) goldenFile {
	l := newLog(t, "kingres.test/golden/a", "g")
	l.grow(60)
	cfg := l.config()
	cfg.Epochs = true
	cfg.Successors = []string{"kingres.test/golden/a2"}
	m := newLog(t, "kingres.test/golden/m", "g")
	m.grow(30)
	r := mustNew(t, Genesis{Rules: RulesVersion, Logs: []LogConfig{cfg, m.config()}})
	f := l.fork(3, "fork")
	f.grow(60)
	s := l.fork(0, "second")
	s.origin = "kingres.test/golden/a2"
	s.grow(30)
	closes := fmt.Sprintf("closes %s 9 %s", l.origin, b64Root(Root(l.leaves[:9])))
	type step struct {
		name string
		tx   []byte
	}
	steps := []step{
		{"submit a 0-5", l.submit(t, 0, 5)},
		{"submit a 5-9", l.submit(t, 5, 9)},
		{"repeat head", l.submit(t, 9, 9)},
		{"stale old size", l.submit(t, 5, 12)},
		{"rollback", l.submit(t, 9, 4)},
		{"fork larger", f.submit(t, 9, 12)},
		{"bad proof", l.badProofSubmit(9, 11)},
		{"unknown log", newLog(t, "kingres.test/golden/none", "n").submit(t, 0, 0)},
		{"submit m 0-7", m.submit(t, 0, 7)},
		{"refusal claim", l.refusalReport(9, 20)},
		{"close wrong head", l.closing(8, 2, "kingres.test/golden/a2", l.priv)},
		{"close undeclared", l.closing(9, 2, "kingres.test/golden/other", l.priv)},
		{"close", l.closing(9, 2, "kingres.test/golden/a2", l.priv)},
		{"close again", l.closing(9, 2, "kingres.test/golden/a2", l.priv)},
		{"closed log grows", l.submit(t, 9, 11)},
		{"successor without lines", s.submit(t, 0, 4)},
		{"successor first", s.submit(t, 0, 4, "epoch 2", closes)},
		{"successor next", s.submit(t, 4, 10, "epoch 2", closes)},
		{"equivocation one note", m.report(newLogFork(m, 2, "x", 30).note(7))},
		{"frozen submit", m.submit(t, 7, 9)},
		{"garbage", []byte("{")},
	}
	var g goldenFile
	g.Rules = RulesVersion
	for i, st := range steps {
		res := r.Apply(int64(i+1), st.tx)
		h := r.StateHash()
		g.Steps = append(g.Steps, goldenStep{Name: st.name, Code: res.Code, Kind: res.Kind, Hash: hex.EncodeToString(h[:])})
	}
	return g
}

func newLogFork(l *tlog, keep int, tag string, n int) *tlog {
	f := l.fork(keep, tag)
	f.grow(n)
	return f
}

func TestGoldenVectorsTieTheRulesToTheCode(t *testing.T) {
	got := goldenRun(t)
	// the vectors only grow: a rule change adds steps for what it changes, it never replaces the old ones with a regenerated file
	if len(got.Steps) < goldenMinSteps {
		t.Fatalf("the golden sequence has %d steps, at least %d are required: extend it, never shorten it", len(got.Steps), goldenMinSteps)
	}
	const path = "testdata/golden.json"
	if os.Getenv("KINGRES_UPDATE_GOLDEN") == "1" {
		b, _ := json.MarshalIndent(got, "", "  ")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want goldenFile
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if want.Rules != got.Rules {
		t.Fatalf("the golden file is for the rule set %q and the code says %q: regenerate it with the change of RulesVersion", want.Rules, got.Rules)
	}
	if len(want.Steps) != len(got.Steps) {
		t.Fatalf("%d steps, golden has %d", len(got.Steps), len(want.Steps))
	}
	var bad []string
	for i := range want.Steps {
		if want.Steps[i] != got.Steps[i] {
			bad = append(bad, fmt.Sprintf("step %d %q: got code %d kind %q hash %s..., golden code %d kind %q hash %s...", i, got.Steps[i].Name, got.Steps[i].Code, got.Steps[i].Kind, got.Steps[i].Hash[:12], want.Steps[i].Code, want.Steps[i].Kind, want.Steps[i].Hash[:12]))
		}
	}
	if len(bad) > 0 {
		t.Fatalf("the decisions or the state hash changed without a new rule set (change RulesVersion, regenerate the golden file, upgrade the validators together):\n%s", strings.Join(bad, "\n"))
	}
}

func TestRuleSetIsInTheGenesisTheStateAndTheHash(t *testing.T) {
	l := newLog(t, "kingres.test/log1", "a")
	if _, err := New(Genesis{Rules: "kingres-notary-rules/0", Logs: []LogConfig{l.config()}}); err == nil {
		t.Fatal("a genesis of another rule set was accepted")
	}
	r := mustNew(t, Genesis{Rules: RulesVersion, Logs: []LogConfig{l.config()}})
	if _, err := Unmarshal([]byte(strings.Replace(string(r.Marshal()), RulesVersion, "kingres-notary-rules/0", 1))); err == nil {
		t.Fatal("a state of another rule set was read")
	}
	if !strings.Contains(string(r.paramsLeaf()), RulesVersion) {
		t.Fatal("the rule set is not in the parameters leaf: binaries of different rules would not differ in the application hash")
	}
}
