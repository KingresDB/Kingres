// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The capability gate (owner decision R-INT-1): the mode is gated on the objects of the extension that every active primary has, never on a version number. The
// tests of the PostgreSQL side (what a node answers to the look-up) are in pgext_test.go; these are about what the service does with the answer.

// A primary that lacks any one object refuses every stage above off, with the code av_objects_missing and the object named; no node is changed. This is the test that
// a check which accepts a node lacking one object fails (the mutant: baseReasons ignores Missing, or missingObjects skips an object).
func TestCapabilityEveryObjectMissingOnAPrimaryRefusesTheMode(t *testing.T) {
	for _, obj := range RequiredObjects() {
		for _, primary := range []int32{1, 3, 5} {
			t.Run(strings.ReplaceAll(obj, " ", "_")+"_node"+string(rune('0'+primary)), func(t *testing.T) {
				r := newRig(t)
				r.steady(testDB, ModeOff, 0)
				r.fake.With(primary, func(n *FakeNode) { n.Missing = []string{obj} })
				_, err := r.change(testDB, ModeRecord, "")
				if got := refusalCode(err); got != CodeObjectsMissing {
					t.Fatalf("refusal code %q (%v), want %s", got, err, CodeObjectsMissing)
				}
				var p *problem.Problem
				if !errors.As(err, &p) || !strings.Contains(p.Detail, obj) {
					t.Fatalf("the refusal does not name %q: %v", obj, err)
				}
				if r.fake.Count("SetMode")+r.fake.Count("PushCluster")+r.fake.Count("SetWindowAction") > 0 {
					t.Fatalf("a refused request changed something: %v", r.fake.Calls())
				}
			})
		}
	}
}

// A node that has every object is capable whatever version text it reports, and one that reports the version the design once named is refused when it lacks an object.
func TestCapabilityIsNotAVersionNumber(t *testing.T) {
	for _, ver := range []string{"0.10", "0.11", "0.12", "0.13", "9.9"} {
		r := newRig(t)
		r.steady(testDB, ModeOff, 0)
		r.fake.With(3, func(n *FakeNode) { n.Version = ver })
		if _, err := r.change(testDB, ModeRecord, ""); err != nil {
			t.Fatalf("version %q with every object is refused: %v", ver, err)
		}
	}
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	r.fake.With(3, func(n *FakeNode) { n.Version = "0.11"; n.Missing = []string{"table kingres.av_cluster"} })
	if _, err := r.change(testDB, ModeRecord, ""); refusalCode(err) != CodeObjectsMissing {
		t.Fatalf("version 0.11 without a table is not capable: %v", err)
	}
}

// The check is about the primaries: a standby that lacks an object does not refuse the mode (it follows its primary with the write-ahead log), but the status
// shows what it lacks. A primary of any group that lacks one is the refusal (the test above).
func TestCapabilityStandbyIsNotTheGate(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	r.fake.With(4, func(n *FakeNode) { n.Missing = []string{"table kingres.av_state"} })
	if _, err := r.change(testDB, ModeRecord, ""); err != nil {
		t.Fatalf("a standby that lacks a table refused the mode: %v", err)
	}
	m := r.status(testDB)
	if m["supported"] != true {
		t.Fatalf("a standby decided supported: %v", m["supported"])
	}
	for _, n := range m["nodes"].([]any) {
		nm := n.(map[string]any)
		if nm["nodeId"].(float64) == 4 {
			d, _ := nm["detail"].(string)
			if !strings.Contains(d, "table kingres.av_state") || nm["mode"] != nil {
				t.Fatalf("the node does not say what it lacks: %v", nm)
			}
		}
	}
}

// The status of a cluster with an incomplete primary: not supported, blocking names the node, and the detail of the node lists what is missing (at most three, then a count).
func TestCapabilityStatusSaysWhatIsMissing(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeRecord, time.Hour)
	r.fake.With(5, func(n *FakeNode) {
		n.Missing = []string{"function a", "function b", "function c", "table d", "table e"}
	})
	m := r.status(testDB)
	if m["supported"] != false {
		t.Fatalf("supported: %v", m["supported"])
	}
	b := m["blocking"].(map[string]any)
	if b["reason"] != "unsupported" || !strings.Contains(b["message"].(string), "function a, function b, function c and 2 more") {
		t.Fatalf("%v", b)
	}
}

// Lowering the mode needs the primaries only, and a primary that lacks an object stops that too: the control plane does not call a node it cannot trust to have the
// functions.
func TestCapabilityStopsALoweringStepOnAPrimary(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeRecord, time.Hour)
	r.fake.With(3, func(n *FakeNode) { n.Missing = []string{"function kingres.av_set_mode(text,text)"} })
	if _, err := r.change(testDB, ModeOff, ""); refusalCode(err) != CodeObjectsMissing {
		t.Fatalf("lowering with an incomplete primary: %v", err)
	}
}

// missingObjects is the pure rule: every required object must have a row that says present, the result text of a function that returns rows must be the seams
// document's, and the service role must be able to execute every function.
func TestMissingObjectsRule(t *testing.T) {
	full := func() []objectRow {
		var rows []objectRow
		for _, f := range requiredFunctions {
			rows = append(rows, objectRow{"function", f.Identity, true, f.Result, true})
		}
		for _, r := range requiredRelations {
			rows = append(rows, objectRow{"table", r, true, "", true})
		}
		return rows
	}
	if m := missingObjects(full()); len(m) != 0 {
		t.Fatalf("a complete node is missing %v", m)
	}
	if m := missingObjects(nil); len(m) != len(RequiredObjects()) {
		t.Fatalf("a node that answered no row lacks everything: %v", m)
	}
	for i := range full() {
		rows := full()
		rows[i].Present = false
		if m := missingObjects(rows); len(m) != 1 {
			t.Fatalf("row %d absent: %v", i, m)
		}
		rows = append(full()[:i], full()[i+1:]...)
		if m := missingObjects(rows); len(m) != 1 {
			t.Fatalf("row %d not answered: %v", i, m)
		}
	}
	rows := full()
	rows[0].Result = rows[0].Result + ", extra text"
	if m := missingObjects(rows); len(m) != 1 || !strings.Contains(m[0], "columns") {
		t.Fatalf("a changed column list is not caught: %v", m)
	}
	rows = full()
	rows[len(requiredFunctions)-1].CanExecute = false
	if m := missingObjects(rows); len(m) != 1 || !strings.Contains(m[0], "may not execute") {
		t.Fatalf("a function the service role cannot execute is not caught: %v", m)
	}
}

// The list of objects is the one in the seams document, in the words the refusal uses, and each function is called by a statement that the seam sends.
func TestRequiredObjectsAreTheSeamsOnes(t *testing.T) {
	b, ok := seamsDoc()
	if !ok {
		t.Skip("the seams document is not next to the source (a staged test binary): set KINGRES_SEAMS_DOC")
	}
	doc := string(b)
	for _, o := range RequiredObjects() {
		if !strings.Contains(doc, "`"+strings.TrimPrefix(strings.TrimPrefix(o, "function "), "table ")+"`") {
			t.Errorf("the seams document does not list the required object %s", o)
		}
	}
	if !strings.Contains(doc, "R-INT-1") {
		t.Error("the seams document does not state the decision R-INT-1")
	}
	for _, f := range requiredFunctions {
		name := f.Identity[:strings.Index(f.Identity, "(")]
		found := false
		for _, sql := range Statements() {
			if strings.Contains(sql, name+"(") {
				found = true
			}
		}
		if !found {
			t.Errorf("no statement of the seam calls the required function %s", name)
		}
	}
	for name, sql := range Statements() {
		for _, m := range strings.Fields(strings.NewReplacer("(", " ", ")", " ").Replace(sql)) {
			if strings.HasPrefix(m, "kingres.av_") {
				known := false
				for _, f := range requiredFunctions {
					if strings.HasPrefix(f.Identity, m+"(") {
						known = true
					}
				}
				if !known {
					t.Errorf("%s calls %s, which is not in the list of required objects", name, m)
				}
			}
		}
	}
}
