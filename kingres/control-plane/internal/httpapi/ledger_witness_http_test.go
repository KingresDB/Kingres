// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// fakeWitnesses answers like internal/ledgerwitness does, with fixed data; it records what reached it.
type fakeWitnesses struct {
	fail     error
	create   api.LedgerWitnessCreate
	update   api.LedgerWitnessUpdate
	settings api.LedgerWitnessSettingsUpdate
	id       int64
	actor    string
}

func aWitness() api.LedgerWitness {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mon := "https://mon.example.net/m"
	return api.LedgerWitness{ID: 4, Name: "w1", SubmissionURL: "https://w1.example.net", MonitorURL: &mon, VKey: "w1.example+0a1b2c3d+AQ==", Operator: "Example Org",
		IndependentOfLogOperator: true, Enabled: true, Status: "ok", LastCosignedSize: 12, LastCosignedAt: &at}
}

func (f *fakeWitnesses) List(context.Context) (api.LedgerWitnessList, error) {
	return api.LedgerWitnessList{Items: []api.LedgerWitness{aWitness()},
		Settings: api.LedgerWitnessSettings{Threshold: 1, MaxCosignatureAgeSeconds: 86400, MaxCosignatureSkewSeconds: 300},
		Summary:  api.LedgerWitnessSummary{Listed: 1, Enabled: 1, Independent: 1, PolicyValid: true, Warnings: []string{}, Statement: "text"}}, f.fail
}
func (f *fakeWitnesses) Add(_ context.Context, actor string, in api.LedgerWitnessCreate) (api.LedgerWitness, error) {
	f.actor, f.create = actor, in
	return aWitness(), f.fail
}
func (f *fakeWitnesses) Update(_ context.Context, id int64, in api.LedgerWitnessUpdate) (api.LedgerWitness, error) {
	f.id, f.update = id, in
	return aWitness(), f.fail
}
func (f *fakeWitnesses) Remove(_ context.Context, id int64) error { f.id = id; return f.fail }
func (f *fakeWitnesses) UpdateSettings(_ context.Context, in api.LedgerWitnessSettingsUpdate) (api.LedgerWitnessSettings, error) {
	f.settings = in
	return api.LedgerWitnessSettings{Threshold: 2, MaxCosignatureAgeSeconds: 3600, MaxCosignatureSkewSeconds: 300}, f.fail
}
func (f *fakeWitnesses) Policy(context.Context) (api.LedgerWitnessPolicy, error) {
	return api.LedgerWitnessPolicy{WitnessPolicy: map[string]any{"threshold": 2}, Member: `"witness_policy": {}`, Warnings: []string{}, Note: "n"}, f.fail
}

func TestLedgerWitnessOperationsMatchTheContractTheRolesAndTheLeaderRule(t *testing.T) {
	fake := &fakeWitnesses{}
	e := newEnv(t, func(d *Deps) { d.LedgerWitnesses = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, admin, ops := e.token(auth.RoleReadonly), e.token(auth.RoleAdmin), e.token(auth.RoleOps)
	create := map[string]any{"name": "w1", "submissionUrl": "https://w1.example.net", "vkey": "w1.example+0a1b2c3d+AQ==", "independentOfLogOperator": true, "enabled": true}
	for _, c := range []struct {
		op, method, path string
		body             any
		bearer           string
		want             string
		code             int
	}{
		{"listLedgerWitnesses", "GET", "/api/v1/ledger/witnesses", nil, ro, "200", 200},
		{"addLedgerWitness", "POST", "/api/v1/ledger/witnesses", create, admin, "201", 201},
		{"updateLedgerWitness", "PATCH", "/api/v1/ledger/witnesses/4", map[string]any{"enabled": false, "monitorUrl": ""}, admin, "200", 200},
		{"updateLedgerWitnessSettings", "PUT", "/api/v1/ledger/witness-settings", map[string]any{"threshold": 2}, admin, "200", 200},
		{"getLedgerWitnessPolicy", "GET", "/api/v1/ledger/witness-policy", nil, ro, "200", 200},
	} {
		w := e.do(req{method: c.method, path: c.path, body: c.body, bearer: c.bearer})
		if w.Code != c.code {
			t.Fatalf("%s: %d %s", c.op, w.Code, w.Body.String())
		}
		if err := chk.validateResponse(c.op, c.want, w.Body.Bytes()); err != nil {
			t.Errorf("%s does not match the contract: %v\n%s", c.op, err, w.Body.String())
		}
		if !forwardsToLeader(operationOf(t, c.op)) {
			t.Errorf("%s is not run by the leader", c.op)
		}
		if c.bearer != ro {
			wantProblem(t, e.do(req{method: c.method, path: c.path, body: c.body, bearer: ro}), 403, "forbidden")
			wantProblem(t, e.do(req{method: c.method, path: c.path, body: c.body, bearer: ops}), 403, "forbidden")
		}
	}
	if w := e.do(req{method: "DELETE", path: "/api/v1/ledger/witnesses/4", bearer: admin}); w.Code != 204 {
		t.Errorf("delete: %d", w.Code)
	}
	wantProblem(t, e.do(req{method: "DELETE", path: "/api/v1/ledger/witnesses/4", bearer: ops}), 403, "forbidden")
	if fake.id != 4 || fake.settings.Threshold == nil || *fake.settings.Threshold != 2 || fake.create.Name != "w1" || !fake.create.Enabled || fake.actor == "" {
		t.Errorf("what reached the service: %+v %+v %q", fake.create, fake.settings, fake.actor)
	}
	if fake.update.MonitorURL == nil || *fake.update.MonitorURL != "" || fake.update.Enabled == nil || *fake.update.Enabled {
		t.Errorf("%+v", fake.update)
	}
	// a body with a member that the contract does not know is refused, and a path id that is not a number
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/ledger/witnesses", body: map[string]any{"name": "w", "extra": 1}, bearer: admin}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "PATCH", path: "/api/v1/ledger/witnesses/x", body: map[string]any{}, bearer: admin}), 400, "validation_failed")
	// the problems of the service reach the client as they are, and an error of the store is a 503 without its text
	fake.fail = problem.New(problem.LedgerWitnessPolicyInvalid, "k is too small")
	wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/ledger/witness-settings", body: map[string]any{"threshold": 1}, bearer: admin}), 422, "ledger_witness_policy_invalid")
	fake.fail = errors.New("pg: connection refused at /secret/path")
	w := e.do(req{method: "GET", path: "/api/v1/ledger/witnesses", bearer: ro})
	wantProblem(t, w, 503, "service_unavailable")
	if contains(w.Body.String(), "secret") {
		t.Errorf("the text of the error leaked: %s", w.Body.String())
	}
	// a server without the service answers that it is not supported
	e2 := newEnv(t)
	e2.initialize()
	wantProblem(t, e2.do(req{method: "GET", path: "/api/v1/ledger/witnesses", bearer: e2.token(auth.RoleReadonly)}), 422, "unsupported_operation")
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
