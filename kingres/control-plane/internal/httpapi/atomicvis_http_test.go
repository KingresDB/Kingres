// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/atomicvis"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// fakeAV answers like internal/atomicvis does, with fixed data (the contract 0.51.0 operations, phase 8, not released).
type fakeAV struct {
	db      string
	req     api.SetAtomicVisibilityRequest
	actor   string
	kill    *bool
	fail    error
	refusal error
}

func s1(s string) *string { return &s }

func (f *fakeAV) Status(_ context.Context, db string) (api.AtomicVisibility, error) {
	f.db = db
	if f.fail != nil {
		return api.AtomicVisibility{}, f.fail
	}
	t := true
	ready := 4180.5
	return api.AtomicVisibility{
		Database: db, Mode: "observe", Scope: "autocommit", Supported: true, ClusterReady: true,
		Kill: api.AtomicVisibilityKill{PendingServerIds: []string{}},
		Nodes: []api.AtomicVisibilityNode{
			{NodeID: 1, ShardGroupID: 0, ServerID: "srv-a", Role: "primary", Reachable: true, Version: s1("0.11"), Mode: s1("observe"), Recording: &t, Kill: new(bool), GroupReady: &t, ReadySeconds: &ready,
				ClusterReady: &t, SettingsMatch: &t, DtxWindowAction: s1("count"), Young: new(bool), ClockAnomaly: new(bool)},
			{NodeID: 2, ShardGroupID: 0, ServerID: "srv-b", Role: "standby", Reachable: false, Detail: s1("connection refused")},
		},
		Blocking: &api.AtomicVisibilityBlocking{ShardGroupID: new(int32), NodeID: new(int32), ServerID: s1("srv-a"), Reason: "notReady", Message: "Group 0 is not ready."},
		Settings: api.AtomicVisibilitySettings{DtxWindowMs: 1000, DtxWindowAction: "count", SlopMs: 500, WtMs: 3000, WaitTimeoutMs: 5000, MaxRounds: 20, YoungWaitMs: 6000, MemberRetentionMs: 60000,
			MemberMaxRows: 5000000, MaxParts: 16, AvoidRepartition: true, ExpectedSettingsHash: "0123456789abcdef0123456789abcdef", SettingsValid: true, SettingsProblems: []api.AtomicVisibilityReason{}},
		Metrics: []api.AtomicVisibilityMetric{{Name: "av_shadow_violations_total", Labels: map[string]string{}, Value: 12}},
		Switch:  api.AtomicVisibilitySwitch{NextMode: s1("enforce"), Reasons: []api.AtomicVisibilityReason{{Code: "av_window_action", Object: "node 1", Message: "node 1 has dtx_window_action count"}}},
		Partial: true,
	}, nil
}

func (f *fakeAV) RequestSet(_ context.Context, actor, db string, req api.SetAtomicVisibilityRequest) (task.Task, error) {
	f.db, f.req, f.actor = db, req, actor
	if f.refusal != nil {
		return task.Task{}, f.refusal
	}
	t := fakeTask("atomicVisibility.setMode")
	t.SubjectType, t.SubjectID = "database", db
	return t, f.fail
}

func (f *fakeAV) SetKill(_ context.Context, actor string, on bool) (api.AtomicVisibilityKill, error) {
	f.actor, f.kill = actor, &on
	if f.fail != nil {
		return api.AtomicVisibilityKill{}, f.fail
	}
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return api.AtomicVisibilityKill{Active: on, Since: &now, By: &actor, PendingServerIds: []string{"srv-b"}}, nil
}

var _ AtomicVisibilityService = (*fakeAV)(nil)
var _ AtomicVisibilityService = (*atomicvis.Service)(nil)

func TestAtomicVisibilityOperationsMatchTheContractAndTheRoles(t *testing.T) {
	fake := &fakeAV{}
	e := newEnv(t, func(d *Deps) { d.AtomicVisibility = fake })
	e.mem.DBs = []api.Database{{Name: "shop", Status: "ready"}}
	e.initialize()
	chk := newSchemaChecker(t)
	admin, ops, ro := e.token(auth.RoleAdmin), e.token(auth.RoleOps), e.token(auth.RoleReadonly)

	// The read: readonly may; the leader answers it; the answer is the contract's, with the fake's content.
	w := e.do(req{method: "GET", path: "/api/v1/databases/shop/atomic-visibility", bearer: ro})
	if w.Code != 200 || fake.db != "shop" {
		t.Fatalf("getAtomicVisibility: %d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("getAtomicVisibility", "200", w.Body.Bytes()); err != nil {
		t.Errorf("does not match the contract: %v\n%s", err, w.Body.String())
	}
	if !forwardsToLeader(operationOf(t, "getAtomicVisibility")) {
		t.Error("the read is not forwarded to the leader")
	}
	// A database that does not exist is 404 and the service is not asked.
	fake.db = ""
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/databases/nosuch/atomic-visibility", bearer: ro}), 404, "not_found")
	if fake.db != "" {
		t.Error("the service was asked about a database that does not exist")
	}
	// Without a role: 401; the role kingres_stats is below readonly.
	if w := e.do(req{method: "GET", path: "/api/v1/databases/shop/atomic-visibility"}); w.Code != 401 {
		t.Errorf("no session: %d", w.Code)
	}
	if w := e.do(req{method: "GET", path: "/api/v1/databases/shop/atomic-visibility", bearer: e.token(auth.RoleStats)}); w.Code != 403 {
		t.Errorf("stats: %d", w.Code)
	}

	// The change is a task of the database; the body is closed; only an administrator may.
	w = e.do(req{method: "PUT", path: "/api/v1/databases/shop/atomic-visibility", bearer: admin, body: map[string]any{"mode": "enforce", "scope": "statements"}})
	if w.Code != 202 || w.Header().Get("Location") != "/api/v1/tasks/41" {
		t.Fatalf("setAtomicVisibility: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if err := chk.validateSchema("Task", w.Body.Bytes()); err != nil {
		t.Error(err)
	}
	if fake.req.Mode != "enforce" || *fake.req.Scope != "statements" || fake.db != "shop" || fake.actor == "" {
		t.Errorf("what reached the service: %+v %s %q", fake.req, fake.db, fake.actor)
	}
	wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/databases/shop/atomic-visibility", bearer: admin, body: map[string]any{"mode": "record", "x": 1}}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/databases/nosuch/atomic-visibility", bearer: admin, body: map[string]any{"mode": "record"}}), 404, "not_found")
	for name, tok := range map[string]string{"ops": ops, "readonly": ro} {
		if w := e.do(req{method: "PUT", path: "/api/v1/databases/shop/atomic-visibility", bearer: tok, body: map[string]any{"mode": "record"}}); w.Code != 403 {
			t.Errorf("setting the mode with the role %s: %d", name, w.Code)
		}
	}
	// A refusal keeps its code, its status and its reasons.
	fake.refusal = atomicvis.Refusal([]atomicvis.Reason{{Code: "av_cluster_not_ready", Object: "group 1", Message: "Group 1 is not ready (restore)."}, {Code: "av_settings_differ", Object: "node 3", Message: "node 3 has another window."}})
	m := wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/databases/shop/atomic-visibility", bearer: admin, body: map[string]any{"mode": "observe"}}), 409, "av_cluster_not_ready")
	rs, _ := m["reasons"].([]any)
	if len(rs) != 2 || rs[0].(map[string]any)["object"] != "group 1" || rs[1].(map[string]any)["code"] != "av_settings_differ" {
		t.Errorf("reasons: %v", m["reasons"])
	}
	if !strings.Contains(m["detail"].(string), "restore") {
		t.Errorf("detail: %v", m["detail"])
	}
	fake.refusal = atomicvis.Refusal([]atomicvis.Reason{{Code: "av_objects_missing", Object: "node 3", Message: "node 3 lacks function kingres.av_set_kill(boolean)."}})
	wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/databases/shop/atomic-visibility", bearer: admin, body: map[string]any{"mode": "record"}}), 422, "av_objects_missing")
	fake.refusal = problem.New(problem.OperationInProgress, "busy")
	wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/databases/shop/atomic-visibility", bearer: admin, body: map[string]any{"mode": "record"}}), 409, "operation_in_progress")
	fake.refusal = nil

	// The kill switch: POST kills, DELETE unkills, 200 with the state; an administrator only.
	for _, c := range []struct {
		method, op string
		on         bool
	}{{"POST", "killAtomicVisibility", true}, {"DELETE", "unkillAtomicVisibility", false}} {
		w := e.do(req{method: c.method, path: "/api/v1/atomic-visibility/kill", bearer: admin})
		if w.Code != 200 || fake.kill == nil || *fake.kill != c.on {
			t.Fatalf("%s: %d %s", c.op, w.Code, w.Body.String())
		}
		if err := chk.validateResponse(c.op, "200", w.Body.Bytes()); err != nil {
			t.Errorf("%s does not match the contract: %v", c.op, err)
		}
		fake.kill = nil
		if w := e.do(req{method: c.method, path: "/api/v1/atomic-visibility/kill", bearer: ops}); w.Code != 403 || fake.kill != nil {
			t.Errorf("%s with the role ops: %d", c.op, w.Code)
		}
		if !forwardsToLeader(operationOf(t, c.op)) {
			t.Errorf("%s is not forwarded to the leader", c.op)
		}
	}

	// An error of the service that is not a problem is a 503 without its text.
	fake.fail = errors.New("dial tcp 10.1.2.3:5432: connect: connection refused (password=hunter2)")
	w = e.do(req{method: "GET", path: "/api/v1/databases/shop/atomic-visibility", bearer: ro})
	if w.Code != 503 || strings.Contains(w.Body.String(), "hunter2") || strings.Contains(w.Body.String(), "10.1.2.3") {
		t.Errorf("an internal error: %d %s", w.Code, w.Body.String())
	}
	fake.fail = nil

	// What the audit log holds: the operations and the mode, nothing else of the request.
	var sb strings.Builder
	for _, ev := range e.audit.Events() {
		b, _ := json.Marshal(ev)
		sb.Write(b)
	}
	got := sb.String()
	for _, want := range []string{"setAtomicVisibility", "killAtomicVisibility", "unkillAtomicVisibility"} {
		if !strings.Contains(got, want) {
			t.Errorf("the audit log lacks %s", want)
		}
	}
}

// Without the service the four operations answer "not supported" after the checks.
func TestAtomicVisibilityNotSupportedWithoutTheService(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/databases/shop/atomic-visibility", bearer: admin}), 422, "unsupported_operation")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/atomic-visibility/kill", bearer: admin}), 422, "unsupported_operation")
}
