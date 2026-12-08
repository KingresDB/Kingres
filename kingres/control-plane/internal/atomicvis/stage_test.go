// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// Refusals at the request: the mode is a staged rollout (design 9.2) and every refusal has the code of the contract and names what is wrong.

func TestRequestRefusals(t *testing.T) {
	retention := Defaults().MemberRetention + Defaults().Wt()
	for _, tc := range []struct {
		name   string
		setup  func(r *rig)
		to     Mode
		scope  string
		code   string
		inText string
	}{
		{"off straight to observe", func(r *rig) { r.steady(testDB, ModeOff, 0) }, ModeObserve, "", "av_invalid_transition", "next stage after \"off\" is \"record\""},
		{"off straight to enforce", func(r *rig) { r.steady(testDB, ModeOff, 0) }, ModeEnforce, "", "av_invalid_transition", "one stage at a time"},
		{"record straight to enforce", func(r *rig) { r.steady(testDB, ModeRecord, time.Hour) }, ModeEnforce, "", "av_invalid_transition", "\"observe\""},
		{"the same mode", func(r *rig) { r.steady(testDB, ModeRecord, time.Hour) }, ModeRecord, "", "av_invalid_transition", "already"},
		{"a node does not answer", func(r *rig) { r.steady(testDB, ModeOff, 0); r.fake.With(5, func(n *FakeNode) { n.Reachable = false }) }, ModeRecord, "", "av_node_unreachable", "node 5"},
		{"a standby does not answer (way up)", func(r *rig) { r.steady(testDB, ModeOff, 0); r.fake.With(4, func(n *FakeNode) { n.Reachable = false }) }, ModeRecord, "", "av_node_unreachable", "node 4"},
		{"a primary lacks one object", func(r *rig) {
			r.steady(testDB, ModeOff, 0)
			r.fake.With(3, func(n *FakeNode) { n.Missing = []string{"function kingres.av_set_kill(boolean)"} })
		}, ModeRecord, "", "av_objects_missing", "function kingres.av_set_kill(boolean)"},
		{"the primary of the last group lacks a table", func(r *rig) {
			r.steady(testDB, ModeOff, 0)
			r.fake.With(5, func(n *FakeNode) { n.Missing = []string{"table kingres.av_state"} })
		}, ModeRecord, "", "av_objects_missing", "node 5"},
		{"a primary has no extension at all", func(r *rig) {
			r.steady(testDB, ModeOff, 0)
			r.fake.With(1, func(n *FakeNode) { n.Missing = []string{extensionAbsent} })
		}, ModeRecord, "", "av_objects_missing", "node 1"},
		{"record to observe too early", func(r *rig) { r.steady(testDB, ModeRecord, retention-time.Second) }, ModeObserve, "", "av_cluster_not_ready", "1m3s"},
		{"record to observe, a group is not ready", func(r *rig) {
			r.steady(testDB, ModeRecord, time.Hour)
			r.fake.With(3, func(n *FakeNode) { n.db(testDB).GroupReady = false; n.db(testDB).Note = "restore" })
		}, ModeObserve, "", "av_cluster_not_ready", "Group 1 is not ready (restore)"},
		{"record to observe, the cluster is in a gap", func(r *rig) {
			r.steady(testDB, ModeRecord, time.Hour)
			st := r.state(testDB)
			st.ClusterReady, st.GapReason = false, "group 2 was promoted"
			_ = r.store.Put(context.Background(), st)
		}, ModeObserve, "", "av_cluster_not_ready", "group 2 was promoted"},
		{"record to observe, a node holds an older cluster state", func(r *rig) {
			r.steady(testDB, ModeRecord, time.Hour)
			r.fake.With(5, func(n *FakeNode) { n.db(testDB).CatalogVersion = 0 })
		}, ModeObserve, "", "av_cluster_not_ready", "has not acknowledged"},
		{"observe to enforce, a node is young", func(r *rig) {
			r.steady(testDB, ModeObserve, time.Hour)
			r.fake.With(1, func(n *FakeNode) { n.Young = true })
		}, ModeEnforce, "", "av_cluster_not_ready", "young"},
		{"observe to enforce, a clock anomaly", func(r *rig) {
			r.steady(testDB, ModeObserve, time.Hour)
			r.fake.With(1, func(n *FakeNode) { n.ClockAnomaly = true })
		}, ModeEnforce, "", "av_cluster_not_ready", "clock anomaly"},
		{"observe to enforce, a standby has another window", func(r *rig) {
			r.steady(testDB, ModeObserve, time.Hour)
			r.fake.With(6, func(n *FakeNode) { n.DtxWindow = 2 * time.Second })
		}, ModeEnforce, "", "av_settings_differ", "dtx_window"},
		{"observe to enforce, a node runs another mode", func(r *rig) {
			r.steady(testDB, ModeObserve, time.Hour)
			r.fake.With(3, func(n *FakeNode) { n.db(testDB).Mode = ModeRecord })
		}, ModeEnforce, "", "av_settings_differ", "runs the mode"},
		{"observe to enforce, a node has the action rollback already", func(r *rig) {
			r.steady(testDB, ModeObserve, time.Hour)
			r.fake.With(3, func(n *FakeNode) { n.Action = ActionRollback })
		}, ModeEnforce, "", "av_settings_differ", "dtx_window_action"},
		{"the settings are not valid", func(r *rig) { r.steady(testDB, ModeObserve, time.Hour); r.set.Slop = time.Hour }, ModeEnforce, "", "av_settings_differ", "av_slop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			tc.setup(r)
			before := r.state(testDB).Mode
			_, err := r.change(testDB, tc.to, tc.scope)
			if got := refusalCode(err); got != tc.code {
				t.Fatalf("refusal code %q (%v), want %s", got, err, tc.code)
			}
			var p *problem.Problem
			errors.As(err, &p)
			if p.Detail == "" || !contains(p.Detail, tc.inText) {
				t.Fatalf("the detail %q does not say %q", p.Detail, tc.inText)
			}
			rs, ok := p.Reasons.([]Reason)
			if !ok || len(rs) == 0 || rs[0].Code != tc.code || rs[0].Message == "" || rs[0].Object == "" {
				t.Fatalf("reasons: %+v", p.Reasons)
			}
			if len(r.fake.Calls()) > 0 && r.fake.Count("SetMode")+r.fake.Count("PushCluster")+r.fake.Count("SetWindowAction") > 0 {
				t.Fatalf("a refused request changed something: %v", r.fake.Calls())
			}
			if st := r.state(testDB); st.Mode != before {
				t.Fatalf("the stored mode moved to %s", tc.to)
			}
		})
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// A refusal lists every reason, not only the first (the console shows them all).
func TestRefusalListsEveryReason(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeRecord, time.Second)
	r.fake.With(3, func(n *FakeNode) { n.db(testDB).GroupReady = false })
	r.fake.With(5, func(n *FakeNode) { n.Young = true })
	_, err := r.change(testDB, ModeObserve, "")
	var p *problem.Problem
	if !errors.As(err, &p) {
		t.Fatal(err)
	}
	rs := p.Reasons.([]Reason)
	if len(rs) < 3 {
		t.Fatalf("want at least the age of group 0 and 2, the group 1 not ready and the young node: %+v", rs)
	}
}

// The request body is checked: a scope other than the two, a mode that is none, and the scope statements anywhere but in enforce.
func TestRequestValidation(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	for name, req := range map[string]api.SetAtomicVisibilityRequest{
		"no mode":                    {Mode: ""},
		"unknown mode":               {Mode: "strict"},
		"unknown scope":              {Mode: "enforce", Scope: ptr("everything")},
		"statements outside enforce": {Mode: "observe", Scope: ptr("statements")},
	} {
		_, err := r.svc.RequestSet(context.Background(), "alice", testDB, req)
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.ValidationFailed || len(p.Errors) == 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A service without a task engine cannot change a mode, and a second request while a task runs is refused.
func TestRequestNeedsTheEngineAndOneTaskPerDatabase(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeOff, 0)
	cfg := r.svc.cfg
	cfg.StartTask = nil
	_, err := New(cfg).RequestSet(context.Background(), "alice", testDB, api.SetAtomicVisibilityRequest{Mode: "record"})
	if refusalCode(err) != string(problem.UnsupportedOp) {
		t.Fatalf("no engine: %v", err)
	}
	if _, err := r.svc.RequestSet(context.Background(), "alice", testDB, api.SetAtomicVisibilityRequest{Mode: "record"}); err != nil {
		t.Fatal(err)
	}
	_, err = r.svc.RequestSet(context.Background(), "alice", testDB, api.SetAtomicVisibilityRequest{Mode: "record"})
	if refusalCode(err) != string(problem.OperationInProgress) {
		t.Fatalf("a second request while the first is unfinished: %v", err)
	}
}

// The check that the task runs first refuses a change that the request allowed but that the cluster no longer allows when the task starts.
func TestTaskChecksAgain(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeRecord, time.Hour)
	tk, err := r.svc.RequestSet(context.Background(), "alice", testDB, api.SetAtomicVisibilityRequest{Mode: "observe"})
	if err != nil {
		t.Fatal(err)
	}
	r.fake.With(3, func(n *FakeNode) { n.db(testDB).GroupReady = false })
	got := r.run(tk)
	r.mustFail(got, nil, "av_cluster_not_ready")
	if r.fake.Count("SetMode") != 0 || r.state(testDB).Mode != ModeRecord {
		t.Fatal("the mode was set although the second check refused")
	}
}
